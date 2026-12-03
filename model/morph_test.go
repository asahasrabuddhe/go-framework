package model_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"

	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/model"
)

type Commentable interface{ commentable() }

type Imageable interface{ imageable() }

type Episode struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`

	Remarks       []Remark `json:"remarks,omitzero" model:"morph_many,name=commentable"`
	RemarksCount  int      `json:"remarks_count" model:"count"`
	PinnedRemarks []Remark `json:"pinned_remarks,omitzero" model:"morph_many,name=commentable,scope=Highlighted"`
	Cover         *Cover   `json:"cover,omitzero" model:"morph_one,name=imageable"`
	Topics        []Topic  `json:"topics,omitzero" model:"morph_to_many,name=topicable"`
}

func (Episode) TableName() string { return "morphtest_episodes" }

func (*Episode) commentable() {}

func (*Episode) imageable() {}

type Video struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`

	Remarks []Remark `json:"remarks,omitzero" model:"morph_many,name=commentable"`
	Topics  []Topic  `json:"topics,omitzero" model:"morph_to_many,name=topicable"`
}

func (Video) TableName() string { return "morphtest_videos" }

func (Video) MorphName() string { return "clip" }

func (*Video) commentable() {}

type Remark struct {
	ID              int64  `json:"id"`
	Body            string `json:"body"`
	CommentableType string `json:"commentable_type"`
	CommentableID   int64  `json:"commentable_id"`

	Commentable Commentable `json:"commentable,omitzero" model:"morph_to"`
}

func (Remark) TableName() string { return "morphtest_remarks" }

func (Remark) Highlighted(q *model.Builder[Remark]) *model.Builder[Remark] {
	return q.Where("body", "=", "First").OrWhere("body", "=", "Nice")
}

type Cover struct {
	ID            int64   `json:"id"`
	URL           string  `json:"url"`
	ImageableType *string `json:"imageable_type"`
	ImageableID   *int64  `json:"imageable_id"`

	Imageable Imageable `json:"imageable,omitzero" model:"morph_to"`
}

func (Cover) TableName() string { return "morphtest_covers" }

type Topic struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`

	Episodes []Episode `json:"episodes,omitzero" model:"morphed_by_many,name=topicable"`
	Videos   []Video   `json:"videos,omitzero" model:"morphed_by_many,name=topicable"`
}

func (Topic) TableName() string { return "morphtest_topics" }

// morphBlog is the rows that morphed creates, by name.
type morphBlog struct {
	intro, outro Episode
	clip         Video
	rust, golang Topic
}

// morphed creates the tables of the polymorphic tests, fills them, and
// returns conn with Episode and Video as its morphs:
//
//   - Intro (ID 1) and Outro (ID 2) are episodes, and Intro clip (ID 1) is a
//     video, so Intro and the clip share an ID.
//   - Intro has the remarks First and Second, and the clip has Nice. Orphan
//     refers to episode 99, which doesn't exist.
//   - Intro has the cover intro.png. loose.png belongs to nothing.
//   - Intro is tagged go and rust, and the clip rust.
func morphed(t *testing.T, conn *db.DB) (*db.DB, morphBlog) {
	t.Helper()
	ctx := conn.Context(t.Context())
	conn = conn.WithMorphs(Episode{}, Video{})

	schema := conn.Schema()
	tables := []struct {
		name   string
		define func(table *db.Blueprint)
	}{
		{"morphtest_episodes", func(table *db.Blueprint) { table.ID(); table.String("title") }},
		{"morphtest_videos", func(table *db.Blueprint) { table.ID(); table.String("name") }},
		{"morphtest_remarks", func(table *db.Blueprint) { table.ID(); table.String("body"); table.Morphs("commentable") }},
		{"morphtest_covers", func(table *db.Blueprint) { table.ID(); table.String("url"); table.NullableMorphs("imageable") }},
		{"morphtest_topics", func(table *db.Blueprint) { table.ID(); table.String("name") }},
		{"topicables", func(table *db.Blueprint) { table.ForeignID("topic_id"); table.Morphs("topicable") }},
	}
	for _, table := range tables {
		if err := schema.DropIfExists(ctx, table.name); err != nil {
			t.Fatal(err)
		}
		if err := schema.Create(ctx, table.name, table.define); err != nil {
			t.Fatal(err)
		}
	}

	var b morphBlog
	b.intro, b.outro, b.clip = Episode{Title: "Intro"}, Episode{Title: "Outro"}, Video{Name: "Intro clip"}
	b.golang, b.rust = Topic{Name: "go"}, Topic{Name: "rust"}
	for _, err := range []error{
		model.Create(ctx, &b.intro),
		model.Create(ctx, &b.outro),
		model.Create(ctx, &b.clip),
		model.Create(ctx, &b.golang),
		model.Create(ctx, &b.rust),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	err := db.Table("morphtest_remarks").On(conn).Insert(ctx,
		db.Values{"body": "First", "commentable_type": "episode", "commentable_id": b.intro.ID},
		db.Values{"body": "Second", "commentable_type": "episode", "commentable_id": b.intro.ID},
		db.Values{"body": "Nice", "commentable_type": "clip", "commentable_id": b.clip.ID},
		db.Values{"body": "Orphan", "commentable_type": "episode", "commentable_id": 99},
	)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Table("morphtest_covers").On(conn).Insert(ctx,
		db.Values{"url": "intro.png", "imageable_type": "episode", "imageable_id": b.intro.ID},
		db.Values{"url": "loose.png", "imageable_type": nil, "imageable_id": nil},
	)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Table("topicables").On(conn).Insert(ctx,
		db.Values{"topic_id": b.golang.ID, "topicable_type": "episode", "topicable_id": b.intro.ID},
		db.Values{"topic_id": b.rust.ID, "topicable_type": "episode", "topicable_id": b.intro.ID},
		db.Values{"topic_id": b.rust.ID, "topicable_type": "clip", "topicable_id": b.clip.ID},
	)
	if err != nil {
		t.Fatal(err)
	}
	if b.intro.ID != b.clip.ID {
		t.Fatalf("Intro's ID is %d and the clip's is %d, want them equal so the type column decides", b.intro.ID, b.clip.ID)
	}

	return conn, b
}

func remarkBody(r Remark) string    { return r.Body }
func episodeTitle(s Episode) string { return s.Title }
func topicName(t Topic) string      { return t.Name }

// parentOf names the model a remark holds, such as episode Intro.
func parentOf(c Commentable) string {
	switch p := c.(type) {
	case *Episode:
		return "episode " + p.Title
	case *Video:
		return "video " + p.Name
	case nil:
		return "none"
	}

	return fmt.Sprintf("%T", c)
}

func TestMorphToLoadsTheModelEachTypeColumnNames(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, _ = morphed(t, conn)
		ctx := conn.Context(t.Context())

		remarks, err := model.Query[Remark]().
			With("commentable").
			WithQuery("commentable", func(q *model.Builder[Episode]) *model.Builder[Episode] { return q.With("topics") }).
			OrderBy("id").
			Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var parents []string
		for _, r := range remarks {
			parents = append(parents, parentOf(r.Commentable))
		}
		if want := []string{"episode Intro", "episode Intro", "video Intro clip", "none"}; !slices.Equal(parents, want) {
			t.Errorf("the remarks' parents are %v, want %v", parents, want)
		}
		if episode, ok := remarks[0].Commentable.(*Episode); !ok || !slices.Equal(names(episode.Topics, topicName), []string{"go", "rust"}) {
			t.Errorf("the episode's WithQuery loaded %+v, want Intro with its topics go and rust", remarks[0].Commentable)
		}
		if video, ok := remarks[2].Commentable.(*Video); !ok || video.Topics != nil {
			t.Errorf("the video holds %+v, want no topics, since only the episode's WithQuery loads them", remarks[2].Commentable)
		}

		covers, err := model.Query[Cover]().With("imageable").OrderBy("id").Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if episode, ok := covers[0].Imageable.(*Episode); !ok || episode.Title != "Intro" || covers[1].Imageable != nil {
			t.Errorf("the covers hold %v and %v, want Intro and none for null columns", covers[0].Imageable, covers[1].Imageable)
		}

		orphan := remarks[3]
		orphan.Commentable = &Episode{Title: "Held"}
		if err := model.LoadMissing(ctx, &remarks[0], "commentable"); err != nil {
			t.Fatal(err)
		}
		if err := model.Load(ctx, &orphan, "commentable"); err != nil || orphan.Commentable != nil {
			t.Errorf("Load set the orphan's parent to %v (%v), want nil, since episode 99 is gone", orphan.Commentable, err)
		}
	})
}

func TestMorphToLoadsEachTypeWithOneQuery(t *testing.T) {
	var queries atomic.Int64
	conn, err := db.Open(db.Config{URL: "sqlite::memory:", Logger: slog.New(countingHandler{&queries})}, sqlite.Driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	conn, _ = morphed(t, conn)

	queries.Store(0)
	if _, err := model.Query[Remark]().With("commentable").Get(conn.Context(t.Context())); err != nil {
		t.Fatal(err)
	}
	if n := queries.Load(); n != 3 {
		t.Errorf("loading the remarks' episodes and videos ran %d queries, want 3", n)
	}
}

func TestMorphToMergesItsChunks(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, b := morphed(t, conn)
		ctx := conn.Context(t.Context())
		model.SetKeyChunk(t, 1)
		err := db.Table("morphtest_remarks").On(conn).Insert(ctx, db.Values{"body": "Last", "commentable_type": "episode", "commentable_id": b.outro.ID})
		if err != nil {
			t.Fatal(err)
		}

		// Intro, Outro, and episode 99 each load in a query of their own.
		remarks, err := model.Query[Remark]().With("commentable").OrderBy("id").Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var parents []string
		for _, r := range remarks {
			parents = append(parents, parentOf(r.Commentable))
		}
		if want := []string{"episode Intro", "episode Intro", "video Intro clip", "none", "episode Outro"}; !slices.Equal(parents, want) {
			t.Errorf("the remarks' parents are %v, want %v", parents, want)
		}
	})
}

func TestMorphToAnUnknownTypeIsAnError(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, _ = morphed(t, conn)
		ctx := conn.Context(t.Context())
		if err := db.Table("morphtest_remarks").On(conn).Insert(ctx, db.Values{"body": "Lost", "commentable_type": "podcast", "commentable_id": 1}); err != nil {
			t.Fatal(err)
		}

		_, err := model.Query[Remark]().With("commentable").Get(ctx)
		want := `model: a Remark's commentable_type is "podcast", but no model in laravel.Options.Morphs that implements model_test.Commentable has that morph name`
		if err == nil || err.Error() != want {
			t.Errorf("loading a remark on a podcast returned %v, want %q", err, want)
		}
	})
}

func TestMorphManyReadsOnlyItsOwnTypesRows(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, b := morphed(t, conn)
		ctx := conn.Context(t.Context())

		episodes, err := model.Query[Episode]().With("remarks", "cover", "topics").WithCount("remarks").OrderBy("id").Get(ctx)
		if err != nil {
			t.Fatal(err)
		}
		intro, outro := episodes[0], episodes[1]
		if got := names(intro.Remarks, remarkBody); !slices.Equal(got, []string{"First", "Second"}) || intro.RemarksCount != 2 {
			t.Errorf("Intro's remarks are %v, counted %d, want First and Second, not the clip's Nice", got, intro.RemarksCount)
		}
		if outro.Remarks == nil || len(outro.Remarks) != 0 || outro.RemarksCount != 0 || outro.Cover != nil || len(outro.Topics) != 0 {
			t.Errorf("Outro loaded %+v, want no remarks, cover, or topics", outro)
		}
		if intro.Cover == nil || intro.Cover.URL != "intro.png" {
			t.Errorf("Intro's cover is %+v, want intro.png", intro.Cover)
		}
		if got := names(intro.Topics, topicName); !slices.Equal(got, []string{"go", "rust"}) {
			t.Errorf("Intro's topics are %v, want go and rust", got)
		}

		clip, err := model.Query[Video]().With("remarks", "topics").Find(ctx, b.clip.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got, topics := names(clip.Remarks, remarkBody), names(clip.Topics, topicName); !slices.Equal(got, []string{"Nice"}) || !slices.Equal(topics, []string{"rust"}) {
			t.Errorf("the clip's remarks are %v and topics %v, want Nice and rust", got, topics)
		}

		rust, err := model.Query[Topic]().With("episodes", "videos").Find(ctx, b.rust.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(rust.Episodes) != 1 || rust.Episodes[0].Title != "Intro" || len(rust.Videos) != 1 || rust.Videos[0].Name != "Intro clip" {
			t.Errorf("rust tags the episodes %v and videos %v, want Intro and Intro clip", rust.Episodes, rust.Videos)
		}

		related, err := model.Related[Remark](&b.clip, "remarks").Pluck[string](ctx, "body")
		if err != nil || !slices.Equal(related, []string{"Nice"}) {
			t.Errorf("Related read the clip's remarks %v (%v), want Nice", related, err)
		}
	})
}

func TestHasFiltersThroughPolymorphicRelationships(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, _ = morphed(t, conn)
		ctx := conn.Context(t.Context())
		bodies := func(q *model.Builder[Remark]) []string {
			t.Helper()
			remarks, err := q.Get(ctx)
			if err != nil {
				t.Fatal(err)
			}
			return names(remarks, remarkBody)
		}
		remarks := model.Query[Remark]()

		if got := bodies(remarks.Has("commentable")); !slices.Equal(got, []string{"First", "Nice", "Second"}) {
			t.Errorf("Has kept %v, want First, Nice, and Second", got)
		}
		if got := bodies(remarks.DoesntHave("commentable")); !slices.Equal(got, []string{"Orphan"}) {
			t.Errorf("DoesntHave kept %v, want Orphan", got)
		}
		onIntro := remarks.WhereHas("commentable", func(q *model.Builder[Episode]) *model.Builder[Episode] {
			return q.Where("title", "=", "Intro")
		})
		if got := bodies(onIntro); !slices.Equal(got, []string{"First", "Second"}) {
			t.Errorf("WhereHas of episodes titled Intro kept %v, want First and Second, not the clip's Nice", got)
		}
		onVideos := remarks.WhereHas("commentable", func(q *model.Builder[Video]) *model.Builder[Video] { return q })
		if got := bodies(onVideos); !slices.Equal(got, []string{"Nice"}) {
			t.Errorf("WhereHas of videos kept %v, want Nice", got)
		}

		loose, err := model.Query[Cover]().DoesntHave("imageable").Pluck[string](ctx, "url")
		if err != nil || !slices.Equal(loose, []string{"loose.png"}) {
			t.Errorf("DoesntHave on null columns kept %v (%v), want loose.png", loose, err)
		}

		episodes, err := model.Query[Episode]().Has("remarks").Get(ctx)
		if err != nil || !slices.Equal(names(episodes, episodeTitle), []string{"Intro"}) {
			t.Errorf("Has(remarks) kept %v (%v), want Intro only", names(episodes, episodeTitle), err)
		}
		untagged, err := model.Query[Episode]().DoesntHave("topics").Get(ctx)
		if err != nil || !slices.Equal(names(untagged, episodeTitle), []string{"Outro"}) {
			t.Errorf("DoesntHave(topics) kept %v (%v), want Outro", names(untagged, episodeTitle), err)
		}
	})
}

func TestPolymorphicWritesSetTheTypeColumn(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, b := morphed(t, conn)
		ctx := conn.Context(t.Context())

		remark := Remark{Body: "Last"}
		if err := model.CreateRelated(ctx, &b.outro, "remarks", &remark); err != nil {
			t.Fatal(err)
		}
		if remark.CommentableType != "episode" || remark.CommentableID != b.outro.ID {
			t.Errorf("CreateRelated set %s %d, want episode %d", remark.CommentableType, remark.CommentableID, b.outro.ID)
		}

		model.Associate(&remark, "commentable", &b.clip)
		if video, ok := remark.Commentable.(*Video); remark.CommentableType != "clip" || remark.CommentableID != b.clip.ID || !ok || video.Name != "Intro clip" {
			t.Errorf("Associate set %s %d and %v, want clip %d holding the clip", remark.CommentableType, remark.CommentableID, remark.Commentable, b.clip.ID)
		}
		if !model.Associated(&remark, "commentable") {
			t.Error("Associated reported no parent for an associated remark")
		}
		if err := model.Save(ctx, &remark); err != nil {
			t.Fatal(err)
		}
		if err := model.Load(ctx, &remark, "commentable"); err != nil || parentOf(remark.Commentable) != "video Intro clip" {
			t.Errorf("the saved remark loads %s (%v), want the clip", parentOf(remark.Commentable), err)
		}

		cover := Cover{URL: "outro.png"}
		model.Associate(&cover, "imageable", b.outro)
		if err := model.Create(ctx, &cover); err != nil {
			t.Fatal(err)
		}
		if *cover.ImageableType != "episode" || *cover.ImageableID != b.outro.ID {
			t.Errorf("Associate set the nullable columns to %s %d, want episode %d", *cover.ImageableType, *cover.ImageableID, b.outro.ID)
		}

		changes, err := model.Sync(ctx, &b.clip, "topics", []int64{b.golang.ID})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(changes.Attached, []int64{b.golang.ID}) || !slices.Equal(changes.Detached, []int64{b.rust.ID}) {
			t.Errorf("Sync changed %+v, want go attached and rust detached", changes)
		}
		php := Topic{Name: "php"}
		if err := model.CreateRelated(ctx, &b.clip, "topics", &php); err != nil {
			t.Fatal(err)
		}
		if err := model.Attach(ctx, &b.outro, "topics", b.rust.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := model.Detach(ctx, &b.clip, "topics", b.golang.ID); err != nil {
			t.Fatal(err)
		}

		type topicableRow struct {
			TopicID       int64
			TopicableType string
			TopicableID   int64
		}
		rows, err := db.Table("topicables").On(conn).OrderBy("topicable_type").OrderBy("topicable_id").OrderBy("topic_id").Get[topicableRow](ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, row := range rows {
			got = append(got, fmt.Sprintf("%s %d: %d", row.TopicableType, row.TopicableID, row.TopicID))
		}
		want := []string{
			fmt.Sprintf("clip %d: %d", b.clip.ID, php.ID),
			fmt.Sprintf("episode %d: %d", b.intro.ID, b.golang.ID),
			fmt.Sprintf("episode %d: %d", b.intro.ID, b.rust.ID),
			fmt.Sprintf("episode %d: %d", b.outro.ID, b.rust.ID),
		}
		if !slices.Equal(got, want) {
			t.Errorf("the join rows are %v, want %v, with Intro's untouched by the clip's sync", got, want)
		}
	})
}

func TestFindMorphFindsTheModelATypeAndKeyName(t *testing.T) {
	each(t, func(t *testing.T, conn *db.DB) {
		conn, b := morphed(t, conn)
		ctx := conn.Context(t.Context())

		clip, err := model.FindMorph[Commentable](ctx, "clip", fmt.Sprint(b.clip.ID))
		if err != nil || parentOf(clip) != "video Intro clip" {
			t.Errorf("FindMorph(clip) found %s (%v), want the clip", parentOf(clip), err)
		}
		outro, err := model.FindMorph[Commentable](ctx, "episode", b.outro.ID)
		if err != nil || parentOf(outro) != "episode Outro" {
			t.Errorf("FindMorph(episode) found %s (%v), want Outro", parentOf(outro), err)
		}

		var notFound *db.NotFoundError
		for _, ref := range []struct {
			name string
			key  any
		}{{"video", b.clip.ID}, {"episode", 99}, {"episode", "hello"}} {
			if _, err := model.FindMorph[Commentable](ctx, ref.name, ref.key); !errors.As(err, &notFound) {
				t.Errorf("FindMorph(%s, %v) returned %v, want a *db.NotFoundError", ref.name, ref.key, err)
			}
		}
	})
}

func TestLoadedMorphToEncodesAsItsModel(t *testing.T) {
	remark := Remark{ID: 4, Body: "Great video!"}
	model.Associate(&remark, "commentable", Video{ID: 1, Name: "Intro"})

	got, err := json.Marshal(remark)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":4,"body":"Great video!","commentable_type":"clip","commentable_id":1,"commentable":{"id":1,"name":"Intro"}}`
	if string(got) != want {
		t.Errorf("the remark encodes as %s, want %s", got, want)
	}
}

// Untagged counts a morph_to relationship.
type Untagged struct {
	ID              int64
	CommentableType string
	CommentableID   int64

	Commentable      Commentable `model:"morph_to"`
	CommentableCount int         `model:"count"`
}

// Concrete holds a model in a morph_to field.
type Concrete struct {
	ID          int64
	Commentable *Episode `model:"morph_to"`
}

// Unnamed is a morph_many relationship without its name.
type Unnamed struct {
	ID      int64
	Remarks []Remark `model:"morph_many"`
}

// Misnamed names a morph_to relationship its related model doesn't have.
type Misnamed struct {
	ID      int64
	Remarks []Remark `model:"morph_many,name=body"`
}

// Uncommentable reads remarks but doesn't implement Commentable.
type Uncommentable struct {
	ID      int64
	Remarks []Remark `model:"morph_many,name=commentable"`
}

func TestPolymorphicMistakesPanicWithTheFix(t *testing.T) {
	for name, c := range map[string]struct {
		use  func()
		want string
	}{
		"nested past morph to": {
			func() { model.Query[Remark]().With("commentable.topics") },
			`model: Remark's commentable is a morph_to relationship, so "commentable.topics" can't load past it: load each model's relationships with WithQuery("commentable", func(q *model.Builder[M]) *model.Builder[M] { return q.With(...) })`,
		},
		"count a morph to": {
			func() { model.Query[Remark]().WithCount("commentable") },
			"model: Remark's commentable is a morph_to relationship, which refers to one model, so it has no count: filter with Has instead",
		},
		"count field on a morph to": {
			func() { model.Query[Untagged]() },
			"model: Untagged.CommentableCount counts a morph_to relationship, which refers to one model, so it has no count: filter with Has instead",
		},
		"morph to a model": {
			func() { model.Query[Concrete]() },
			"model: Concrete.Commentable is a morph_to relationship, so it's an interface that its models implement, such as Commentable, but it's a *model_test.Episode",
		},
		"no name": {
			func() { model.Query[Unnamed]() },
			`model: Unnamed.Remarks is a morph_many relationship, so its tag names the morph_to relationship or the join table's columns it reads, as in model:"morph_many,name=commentable"`,
		},
		"name of a column": {
			func() { model.Query[Misnamed]().Has("remarks") },
			`model: Remark has no relationship "body": its relationships are commentable`,
		},
		"parent outside the interface": {
			func() { model.Query[Uncommentable]().Has("remarks") },
			"model: Uncommentable's remarks reads Remark's commentable, which holds a model_test.Commentable, but *model_test.Uncommentable doesn't implement model_test.Commentable",
		},
		"builder of another model": {
			func() {
				model.Query[Remark]().WhereHas("commentable", func(q *model.Builder[Topic]) *model.Builder[Topic] { return q })
			},
			"model: the commentable relationship holds a model_test.Commentable, but WhereHas was given a function of a *model.Builder[model_test.Topic], and *model_test.Topic doesn't implement model_test.Commentable",
		},
		"associate another model": {
			func() { model.Associate(&Remark{}, "commentable", &Topic{ID: 1}) },
			"model: Remark's commentable holds a model_test.Commentable, but Associate was given a *model_test.Topic, which doesn't implement it",
		},
		"related through morph to": {
			func() { model.Related[Episode](&Remark{ID: 1}, "commentable") },
			"model: Remark's commentable is a morph_to relationship, which Related can't query: load it with model.Load, or read it with model.FindMorph",
		},
		"no morphs": {
			func() {
				_, _, _ = model.Query[Remark]().Has("commentable").ToSQL(db.Unavailable(nil).Context(context.Background()))
			},
			"model: Has reads the models that implement model_test.Commentable, but laravel.Options.Morphs lists none: add them, such as models.Post{}",
		},
		"where has a model outside morphs": {
			func() {
				query := model.Query[Remark]().WhereHas("commentable", func(q *model.Builder[Video]) *model.Builder[Video] { return q })
				_, _, _ = query.ToSQL(db.Unavailable(nil).WithMorphs(Episode{}).Context(context.Background()))
			},
			"model: WhereHas reads Remark's commentable as a model_test.Video, but laravel.Options.Morphs doesn't list it: add model_test.Video{}",
		},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if got := fmt.Sprint(recover()); got != c.want {
					t.Errorf("panicked with %q, want %q", got, c.want)
				}
			}()
			c.use()
		})
	}
}
