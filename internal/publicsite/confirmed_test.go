package publicsite

import (
	"context"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestPublishingTheSameTextConfirmsIt(t *testing.T) {
	f := newPublicationFixture(t)
	service := New(f.store, nil)
	scope := publicationScope(t, f, f.admin, true)
	const old = "2026-01-02T03:04:05Z"
	age := func() {
		t.Helper()
		if _, err := f.store.DB().Exec(`UPDATE project_publications SET text_confirmed_at=?`, old); err != nil {
			t.Fatal(err)
		}
	}
	read := func() Configuration {
		t.Helper()
		c, err := service.Configuration(t.Context(), scope)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	publish := func(revision int64) {
		t.Helper()
		if w := f.apply(t, Approved{revision, true, testPublicManifest()}, core.NewID("key")); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if read().ConfirmedAt != "" {
		t.Fatal("unpublished text has a confirmed time")
	}
	publish(0)
	if !validPublicationTime(read().ConfirmedAt) {
		t.Fatal("publishing did not record a time")
	}
	age()
	publish(1)
	if c := read(); c.Revision != 1 || c.ConfirmedAt <= old {
		t.Fatal("confirming changed the page or kept the old time", c.Revision, c.ConfirmedAt)
	}
	// Taking the page down says nothing about whether its text is still right.
	age()
	if _, err := service.Unpublish(t.Context(), scope, core.NewID("key"), 1); err != nil {
		t.Fatal(err)
	}
	if c := read(); c.Enabled || c.ConfirmedAt != old {
		t.Fatal("taking the page down changed the confirmed time", c)
	}
}

func TestPageTextNamesOnlyPublishedProjects(t *testing.T) {
	f := newPublicationFixture(t)
	service := New(f.store, nil)
	manifest := testPublicManifest()
	read := func(address string) (string, string, bool) { return service.PageText(context.Background(), address) }
	if title, line, ok := read(manifest.Slug); ok || title != "" || line != "" {
		t.Fatal("an unpublished project was named")
	}
	if w := f.apply(t, Approved{0, true, manifest}, "publish"); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, address := range []string{manifest.Slug, f.project} {
		if title, line, ok := read(address); !ok || title != manifest.Presentation.Name || line == "" {
			t.Fatal(address, title, line, ok)
		}
	}
	if _, err := service.Unpublish(t.Context(), publicationScope(t, f, f.admin, true), "down", 1); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := read(manifest.Slug); ok {
		t.Fatal("a page taken down is still named")
	}
}
