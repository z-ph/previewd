package fake

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/z-ph/previewd/internal/backend"
	"github.com/z-ph/previewd/internal/spec"
)

func TestFake(t *testing.T) {
	ctx := context.Background()
	ref := spec.PRRef{Repo: spec.Repo{Owner: "o", Name: "r"}, Number: 1}
	cfg := &spec.Config{Expose: spec.Endpoint{Service: "web", Port: 3000}}
	var b Backend

	if st, err := b.Status(ctx, ref); err != nil || st.Running() {
		t.Fatalf("status before up: %+v %v", st, err)
	}
	up, err := b.Up(ctx, backend.UpRequest{Ref: ref, Dir: "/src", Config: cfg, RunInit: true})
	if err != nil || up != ref.Project()+":3000" {
		t.Fatalf("up = %q, %v", up, err)
	}
	if _, err := b.Up(ctx, backend.UpRequest{Ref: ref, Dir: "/src2", Config: cfg}); err != nil {
		t.Fatal(err)
	}
	if p, ok := b.Get(ref); !ok || p.Ups != 2 || p.Inits != 1 || p.Dir != "/src2" {
		t.Fatalf("preview = %+v", p)
	}
	if st, _ := b.Status(ctx, ref); !st.Running() {
		t.Fatal("not running after up")
	}
	var buf bytes.Buffer
	if err := b.Logs(ctx, ref, backend.LogsOptions{}, &buf); err != nil || buf.Len() == 0 {
		t.Fatalf("logs: %q %v", buf.String(), err)
	}
	if err := b.Down(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Get(ref); ok {
		t.Fatal("preview survived down")
	}

	boom := errors.New("boom")
	b.UpErr, b.DownErr, b.LogsErr, b.StatusErr = boom, boom, boom, boom
	if _, err := b.Up(ctx, backend.UpRequest{Ref: ref, Config: cfg}); !errors.Is(err, boom) {
		t.Error("UpErr ignored")
	}
	if err := b.Down(ctx, ref); !errors.Is(err, boom) {
		t.Error("DownErr ignored")
	}
	if err := b.Logs(ctx, ref, backend.LogsOptions{}, &buf); !errors.Is(err, boom) {
		t.Error("LogsErr ignored")
	}
	if _, err := b.Status(ctx, ref); !errors.Is(err, boom) {
		t.Error("StatusErr ignored")
	}
	want := []string{"status o/r#1", "up o/r#1 init=true", "up o/r#1 init=false", "status o/r#1", "logs o/r#1", "down o/r#1",
		"up o/r#1 init=false", "down o/r#1", "logs o/r#1", "status o/r#1"}
	if got := b.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %q", got)
	}
}
