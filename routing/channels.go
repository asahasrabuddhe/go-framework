package routing

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"go.laravel.com/broadcast"
	"go.laravel.com/internal/routepattern"
	appscope "go.laravel.com/internal/scope"
	"go.laravel.com/web"
)

// Channels registers authorization callbacks for private and presence
// broadcast channels:
//
//	func Channels(channel *routing.Channels) {
//		channel.Private("orders.{order}", orders.Authorize)
//		channel.Presence("teams.{team}", teams.Join)
//	}
//
// When your application configures Routes.Channels, Laravel mounts
// [Channels.Authorize] at POST /broadcasting/auth using the web middleware
// group. To serve authorization at another path or with different middleware,
// register [Channels.Authorize] on a [Router] directly.
//
// Patterns omit the "private-" or "presence-" prefix. Each {parameter} matches
// one non-empty dot-separated segment and is readable via
// [web.Request.PathValue]. Matching is case-sensitive and stops at the first
// matching pattern, so a refusal does not fall through to later patterns.
// Subscriptions to unmatched or encrypted channels are refused with 403
// Forbidden.
type Channels struct {
	routes     []channelRoute
	connection string
}

type channelRoute struct {
	kind      broadcast.Kind
	pattern   string
	parts     []string
	authorize func(r *web.Request) (*broadcast.Member, bool, error)
}

// Private registers an authorization callback for private channels matching
// pattern, such as "orders.{order}". Guests are refused with 403 Forbidden
// before authorize runs, so user is never nil. Return true to allow the
// subscription:
//
//	channel.Private("orders.{order}", func(r *web.Request, user *models.User) (bool, error) {
//		order, err := model.FromRoute[models.Order](r, "order")
//		if err != nil {
//			return false, err
//		}
//
//		return order.UserID == user.ID, nil
//	})
//
// Returning an error fails the request, except that 401, 403, and 404 errors
// (such as an unauthenticated guest or a missing record) refuse the
// subscription with 403 Forbidden. Private panics if pattern is invalid or
// already registered.
func (c *Channels) Private[U any](pattern string, authorize func(r *web.Request, user *U) (bool, error)) {
	c.add(broadcast.PrivateChannel, pattern, func(r *web.Request) (*broadcast.Member, bool, error) {
		user := r.User[U]()
		if user == nil {
			return nil, false, errUnauthenticated
		}
		allowed, err := authorize(r, user)

		return nil, allowed, err
	})
}

// Presence registers an authorization callback for presence channels matching
// pattern. Guests are refused with 403 Forbidden before join runs, so user is
// never nil. Return the [*broadcast.Member] visible to other channel
// subscribers, or nil to refuse the subscription:
//
//	channel.Presence("teams.{team}", func(r *web.Request, user *models.User) (*broadcast.Member, error) {
//		if strconv.FormatInt(user.TeamID, 10) != r.PathValue("team") {
//			return nil, nil
//		}
//
//		return &broadcast.Member{ID: strconv.FormatInt(user.ID, 10), Info: map[string]any{"name": user.Name}}, nil
//	})
//
// Error handling and panic conditions match [Channels.Private].
func (c *Channels) Presence[U any](pattern string, join func(r *web.Request, user *U) (*broadcast.Member, error)) {
	c.add(broadcast.PresenceChannel, pattern, func(r *web.Request) (*broadcast.Member, bool, error) {
		user := r.User[U]()
		if user == nil {
			return nil, false, errUnauthenticated
		}
		member, err := join(r, user)

		return member, member != nil, err
	})
}

// PrivateRequest registers an authorization callback for private channels
// without resolving a typed user from the request. Use it in reusable packages
// that do not know the application's user type, or for channels authenticated
// without a session user (such as a signed token). The callback is responsible
// for refusing unauthorized visitors.
func (c *Channels) PrivateRequest(pattern string, authorize func(r *web.Request) (bool, error)) {
	c.add(broadcast.PrivateChannel, pattern, func(r *web.Request) (*broadcast.Member, bool, error) {
		allowed, err := authorize(r)

		return nil, allowed, err
	})
}

// PresenceRequest registers an authorization callback for presence channels
// without resolving a typed user from the request, as [Channels.PrivateRequest]
// does for private channels.
func (c *Channels) PresenceRequest(pattern string, join func(r *web.Request) (*broadcast.Member, error)) {
	c.add(broadcast.PresenceChannel, pattern, func(r *web.Request) (*broadcast.Member, bool, error) {
		member, err := join(r)

		return member, member != nil, err
	})
}

// errUnauthenticated marks a guest rejected by Private or Presence before
// invoking its callback.
var errUnauthenticated = errors.New("unauthenticated")

// Via signs channel authorization grants using the named broadcast connection
// instead of the default connection.
func (c *Channels) Via(name string) {
	c.connection = name
}

func (c *Channels) add(kind broadcast.Kind, pattern string, authorize func(r *web.Request) (*broadcast.Member, bool, error)) {
	for _, route := range c.routes {
		if route.kind == kind && route.pattern == pattern {
			panic(fmt.Sprintf("routing: the broadcast channel %s is registered twice", pattern))
		}
	}

	parts := strings.Split(pattern, ".")
	seen := map[string]bool{}
	for _, part := range parts {
		name, isParameter := strings.CutPrefix(part, "{")
		if !isParameter {
			if broadcast.Public(part).Validate() != nil {
				panic(fmt.Sprintf("routing: the broadcast channel %s isn't a channel name with {parameters}", pattern))
			}
			continue
		}
		name, closed := strings.CutSuffix(name, "}")
		if !closed || !routepattern.IsName(name) || seen[name] {
			panic(fmt.Sprintf("routing: the broadcast channel %s has an invalid or repeated parameter %s", pattern, part))
		}
		seen[name] = true
	}

	c.routes = append(c.routes, channelRoute{kind: kind, pattern: pattern, parts: parts, authorize: authorize})
}

// Authorize handles a browser's broadcast channel authorization request,
// reading "channel_name" and "socket_id" from form or JSON input. It responds
// with the signed JSON grant, 403 Forbidden if the subscription is refused, or
// 400 Bad Request if the request is malformed.
//
// Responses set Cache-Control: no-store, private, and Authorize reflashes any
// session flash data so background authorization requests do not consume it.
func (c *Channels) Authorize(r *web.Request) *web.Response {
	res := c.authorize(r)
	res.Header.Set("Cache-Control", "no-store, private")

	return res
}

func (c *Channels) authorize(r *web.Request) *web.Response {
	if r.HasSession() {
		r.Session().Reflash()
	}

	var form struct {
		SocketID    *string `json:"socket_id"`
		ChannelName *string `json:"channel_name"`
	}
	var invalid *web.InputError
	switch err := r.BindInto(&form); {
	case errors.As(err, &invalid) && len(invalid.Fields.Messages("socket_id")) > 0, err == nil && form.SocketID == nil:
		return requires("socket_id")
	case errors.As(err, &invalid):
		return requires("channel_name")
	case err != nil:
		return web.Fail(err)
	}
	socket := *form.SocketID
	if err := broadcast.ValidateSocket(socket); err != nil {
		return web.Fail(err)
	}
	if form.ChannelName == nil {
		return requires("channel_name")
	}
	wire := *form.ChannelName

	var channel broadcast.Channel
	if name, ok := strings.CutPrefix(wire, "private-"); ok && !strings.HasPrefix(name, "encrypted-") {
		channel = broadcast.Private(name)
	} else if name, ok := strings.CutPrefix(wire, "presence-"); ok {
		channel = broadcast.Presence(name)
	} else {
		return refuse(r, slog.LevelWarn, wire, "only private and presence channels need authorization")
	}
	if channel.Validate() != nil {
		return web.Abortf(http.StatusBadRequest, "Invalid broadcast channel name.")
	}

	route, captures, ok := c.match(channel)
	if !ok {
		kind, _, _ := strings.Cut(wire, "-")

		return refuse(r, slog.LevelWarn, wire, fmt.Sprintf("no %s channel in Routes.Channels matches it", kind))
	}
	for name, value := range captures {
		r.SetPathValue(name, value)
	}
	member, allowed, err := route.authorize(r)
	if errors.Is(err, errUnauthenticated) {
		return refuse(r, slog.LevelInfo, wire, "the visitor isn't signed in")
	}
	if err != nil {
		return refused(r, slog.LevelInfo, wire, fmt.Errorf("the channel's callback refused it: %w", err))
	}
	if !allowed {
		return refuse(r, slog.LevelInfo, wire, "the channel's callback refused the user")
	}

	broadcaster := broadcast.From(r)
	if c.connection != "" {
		broadcaster = broadcaster.Via(c.connection)
	}
	grant, err := broadcaster.Authorize(socket, channel, member)
	if err != nil {
		return refused(r, slog.LevelWarn, wire, err)
	}

	return web.JSON(grant)
}

// requires is the response to a request without the field.
func requires(field string) *web.Response {
	return web.Abortf(http.StatusBadRequest, "Broadcast authorization requires a `%s` string.", field)
}

// refused is the response to a callback's or a grant's error. One that
// responds with a 401, 403, or 404, such as an unauthenticated guest, a
// channel parameter with no row, or a connection that can't sign grants,
// refuses the subscription, and the log says why at level. Any other error
// fails the request.
func refused(r *web.Request, level slog.Level, channel string, err error) *web.Response {
	switch web.StatusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return refuse(r, level, channel, err.Error())
	}

	return web.Fail(err)
}

// refuse logs why the subscription to channel was refused, and responds
// with a 403, which tells the browser nothing more.
func refuse(r *web.Request, level slog.Level, channel, reason string) *web.Response {
	appscope.Logger(r).Log(r, level, "broadcast subscription refused", "channel", channel, "reason", reason)

	return web.Abort(http.StatusForbidden)
}

// match returns the first route of the channel's kind that its name
// matches, with the parameters it captures.
func (c *Channels) match(channel broadcast.Channel) (channelRoute, map[string]string, bool) {
	values := strings.Split(channel.Name(), ".")
	for _, route := range c.routes {
		if route.kind != channel.Kind() || len(route.parts) != len(values) {
			continue
		}
		if captures, ok := route.captures(values); ok {
			return route, captures, true
		}
	}

	return channelRoute{}, nil, false
}

func (route channelRoute) captures(values []string) (map[string]string, bool) {
	captures := map[string]string{}
	for i, part := range route.parts {
		value := values[i]
		if value == "" {
			return nil, false
		}
		if name, ok := strings.CutPrefix(part, "{"); ok {
			captures[strings.TrimSuffix(name, "}")] = value
		} else if part != value {
			return nil, false
		}
	}

	return captures, true
}
