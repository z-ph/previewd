package fake

import (
	"context"
	"errors"
	"testing"
)

func TestFake(t *testing.T) {
	ctx := context.Background()
	var p Proxy
	if err := p.AddRoute(ctx, "a.example", "up:1"); err != nil {
		t.Fatal(err)
	}
	if err := p.AddRoute(ctx, "a.example", "up:2"); err != nil {
		t.Fatal(err)
	}
	if r := p.Routes(); len(r) != 1 || r["a.example"] != "up:2" {
		t.Fatalf("routes = %v", r)
	}
	if err := p.RemoveRoute(ctx, "a.example"); err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveRoute(ctx, "a.example"); err != nil {
		t.Fatal(err)
	}
	if len(p.Routes()) != 0 {
		t.Fatal("route survived")
	}
	boom := errors.New("boom")
	p.AddErr, p.RemoveErr = boom, boom
	if !errors.Is(p.AddRoute(ctx, "h", "u"), boom) || !errors.Is(p.RemoveRoute(ctx, "h"), boom) {
		t.Fatal("errors ignored")
	}
}
