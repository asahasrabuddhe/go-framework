package httpclient

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// payload is the body a client sends: one of bytes, a form, or a file.
type payload struct {
	bytes       []byte
	form        url.Values
	file        string
	contentType string
}

// Attachment represents a file uploaded in a multipart form request through
// [Client.Attach]. Create one from in-memory bytes with [AttachData], from a
// file on disk with [AttachFile], or from an incoming upload's Attachment
// method.
type Attachment struct {
	name        string
	contentType string
	data        []byte
	path        string
}

// AttachData creates an [Attachment] from in-memory bytes sent under the given
// file name.
func AttachData(data []byte, name string) Attachment {
	return Attachment{name: name, data: data}
}

// AttachFile creates an [Attachment] backed by a file on disk, streamed as the
// request is sent and reopened on each retry. Relative paths are resolved
// against the application's base path, and the uploaded filename defaults to
// the base name of path.
func AttachFile(path string) Attachment {
	return Attachment{name: filepath.Base(path), path: path}
}

// As returns a copy of a sent under a different filename. Filenames containing
// line breaks or other control characters cause sending the request to fail.
func (a Attachment) As(name string) Attachment {
	a.name = name

	return a
}

// WithMime returns a copy of a sent with contentType instead of the MIME type
// inferred from its filename.
func (a Attachment) WithMime(contentType string) Attachment {
	a.contentType = contentType

	return a
}

// ContentType returns the MIME type used when sending a: the value set with
// [Attachment.WithMime], the type inferred from its filename extension, or
// "application/octet-stream".
func (a Attachment) ContentType() string {
	if a.contentType != "" {
		return a.contentType
	}
	if guessed, _, err := mime.ParseMediaType(mime.TypeByExtension(filepath.Ext(a.name))); err == nil {
		return guessed
	}

	return "application/octet-stream"
}

// attachment is an attachment and the form field it's sent under.
type attachment struct {
	field string
	Attachment
}

// outgoing is a request's body, which open reads from the start for each
// attempt.
type outgoing struct {
	open        func() (io.ReadCloser, error)
	length      int64
	contentType string
}

// body returns the body c sends, or nil when it sends none.
func (c *Client) body() (*outgoing, error) {
	if len(c.attachments) > 0 {
		return c.multipart()
	}

	switch p := c.payload; {
	case p.form != nil:
		encoded := []byte(p.form.Encode())
		return bytesBody(encoded, "application/x-www-form-urlencoded"), nil
	case p.file != "":
		path := c.path(p.file)
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("httpclient: the body file can't be read: %w", err)
		}
		return &outgoing{
			open:        func() (io.ReadCloser, error) { return os.Open(path) },
			length:      info.Size(),
			contentType: p.contentType,
		}, nil
	case p.bytes != nil:
		return bytesBody(p.bytes, p.contentType), nil
	}

	return nil, nil
}

func bytesBody(body []byte, contentType string) *outgoing {
	return &outgoing{
		open:        func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil },
		length:      int64(len(body)),
		contentType: contentType,
	}
}

// multipart returns a multipart form of c's form fields and attachments,
// which streams the files as the request is sent.
func (c *Client) multipart() (*outgoing, error) {
	if c.payload.bytes != nil || c.payload.file != "" {
		return nil, errors.New("httpclient: files can't be attached to a JSON or raw body: give the other fields to Form instead")
	}
	for _, file := range c.attachments {
		// A line break in a field or file name would let it rewrite its
		// part's headers.
		if strings.ContainsFunc(file.field, unicode.IsControl) {
			return nil, fmt.Errorf("httpclient: the %q attachment's field name can't hold a line break or another control character", file.field)
		}
		if strings.ContainsFunc(file.name, unicode.IsControl) {
			return nil, fmt.Errorf("httpclient: the file name of the %s attachment can't hold a line break or another control character", file.field)
		}
	}
	boundary := multipart.NewWriter(io.Discard).Boundary()

	open := func() (io.ReadCloser, error) {
		r, w := io.Pipe()
		go func() {
			w.CloseWithError(c.writeMultipart(w, boundary))
		}()

		return r, nil
	}

	return &outgoing{open: open, length: -1, contentType: "multipart/form-data; boundary=" + boundary}, nil
}

func (c *Client) writeMultipart(w io.Writer, boundary string) error {
	form := multipart.NewWriter(w)
	if err := form.SetBoundary(boundary); err != nil {
		return err
	}
	fields := c.payload.form
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		for _, value := range fields[key] {
			if err := form.WriteField(key, value); err != nil {
				return err
			}
		}
	}

	for _, file := range c.attachments {
		header := textproto.MIMEHeader{}
		header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, quoteEscaper.Replace(file.field), quoteEscaper.Replace(file.name)))
		header.Set("Content-Type", file.ContentType())
		part, err := form.CreatePart(header)
		if err != nil {
			return err
		}
		if err := c.copyAttachment(part, file.Attachment); err != nil {
			return err
		}
	}

	return form.Close()
}

var quoteEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

func (c *Client) copyAttachment(w io.Writer, file Attachment) error {
	if file.path == "" {
		_, err := w.Write(file.data)
		return err
	}

	f, err := os.Open(c.path(file.path))
	if err != nil {
		return fmt.Errorf("httpclient: the %s attachment can't be read: %w", file.name, err)
	}
	defer f.Close()
	_, err = io.Copy(w, f)

	return err
}

// path returns path, relative to the application's base path unless it's
// absolute.
func (c *Client) path(path string) string {
	if filepath.IsAbs(path) {
		return path
	}

	return filepath.Join(c.basePath, path)
}
