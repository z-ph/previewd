package reconcile

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/z-ph/previewd/internal/spec"
	"github.com/z-ph/previewd/internal/store"
)

func TestViews(t *testing.T) {
	w := newWorld(t, nil)
	if views, err := w.r.Views(ctx); err != nil || len(views) != 0 {
		t.Fatalf("%+v, %v", views, err)
	}
	w.mustSync(w.push("a"))
	views, err := w.r.Views(ctx)
	if err != nil || len(views) != 1 {
		t.Fatalf("%+v, %v", views, err)
	}
	v := views[0]
	if v.Ref != ref || v.Status != spec.StatusReady || len(v.Detail.Services) != 1 || !v.ExpiresAt.Equal(w.now.Add(7*24*time.Hour)) {
		t.Errorf("%+v", v)
	}
	w.backend.StatusErr = errors.New("no docker")
	if _, err := w.r.Views(ctx); err == nil {
		t.Error("the backend's error is lost")
	}
}

func TestServices(t *testing.T) {
	w := newWorld(t, nil)
	logs := func(service string) (string, error) {
		var out strings.Builder
		err := w.r.Logs(ctx, ref, service, &out)
		return out.String(), err
	}
	if _, err := logs("app"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("logs without a preview: %v", err)
	}
	w.mustSync(w.push("a"))
	if out, err := logs("app"); err != nil || !strings.Contains(out, ref.String()) {
		t.Errorf("logs: %q, %v", out, err)
	}
	if u, err := w.r.Usage(ctx, ref, "app"); err != nil || u.CPU == "" {
		t.Errorf("usage: %+v, %v", u, err)
	}
	// Not handed to docker, where it could be an option.
	if _, err := logs("--help"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("logs of an unknown service: %v", err)
	}
	if _, err := w.r.Usage(ctx, ref, "--help"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("usage of an unknown service: %v", err)
	}
}
