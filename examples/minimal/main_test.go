package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-pet/pet/petapp"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestMain gives the platform the main thread under nsgo test -target.
func TestMain(m *testing.M) { nsgotest.Main(m) }

func TestDotShipsItsSheetsAndActsBusy(t *testing.T) {
	packs, err := loadPacks()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range packs[0].Policy.Rules {
		if _, err := os.Stat(filepath.Join("resources/pets/dot/sheets", r.File)); err != nil {
			t.Error(err)
		}
	}
	app := nsgotest.Start(t, petapp.App(options(packs)), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop}))
	source := func(id string) string { return app.FindMounted("id:" + id).Image.Source.URI }
	if got := source("sheet1"); got != "asset:pets/dot/sheets/hop.png" {
		t.Fatalf("first clip = %q, want the greeting", got)
	}
	app.Load("id:sheet1", core.Size{Width: 2400, Height: 240})
	app.ClickTray("index:0", core.MouseButtonLeft)
	app.ChoosePopup("Busy")
	if got := source("sheet0"); got != "asset:pets/dot/sheets/busy.png" {
		t.Fatalf("busy shows %q", got)
	}
	app.Load("id:sheet0", core.Size{Width: 2880, Height: 240})
	app.Advance(10 * time.Second)
	if got := source("sheet1"); got != "asset:pets/dot/sheets/busy.png" {
		t.Fatalf("after ten busy seconds the other player has %q, want busy again", got)
	}
}
