package petapp

import (
	"os"
	"slices"
	"testing"

	"github.com/nsgo-dev/nsgo-pet/pet"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestMain gives the platform the main thread under nsgo test -target.
func TestMain(m *testing.M) { nsgotest.Main(m) }

var macOS = nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop})

func packs(t *testing.T) []*pet.Pack {
	t.Helper()
	ps, err := pet.Load(os.DirFS("../testdata/sheets"), "asset:pets")
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

// Pets of a group are listed under its name after the ungrouped ones.
func TestPetSectionsGroup(t *testing.T) {
	ps := []*pet.Pack{{ID: "a", Name: "A"}, {ID: "b", Name: "B", Group: "G"}, {ID: "c", Name: "C"}, {ID: "d", Name: "D", Group: "G"}}
	s := petSections(ps)
	if len(s) != 2 || s[0].Group != "" || len(s[0].Packs) != 2 || s[0].Packs[1].ID != "c" || s[1].Group != "G" || len(s[1].Packs) != 2 || s[1].Packs[1].ID != "d" {
		t.Fatalf("sections = %+v", s)
	}
}

// The tray's menu opens the settings with Command-comma and quits with Command-Q.
func TestTrayMenu(t *testing.T) {
	var opened, quit bool
	m := trayMenu(Chinese, func() { opened = true }, func() { quit = true })
	var labels []string
	for _, it := range m {
		if it.Separator {
			continue
		}
		labels = append(labels, it.Label+" "+it.Shortcut)
		it.OnSelect()
	}
	if !slices.Equal(labels, []string{"设置 mod+,", "退出 mod+q"}) || !opened || !quit {
		t.Fatalf("menu %v, opened %v, quit %v", labels, opened, quit)
	}
}

func trayLabels(app *nsgotest.App) []string {
	app.ClickTray("index:0", core.MouseButtonLeft)
	var labels []string
	for _, it := range app.PopupMenu {
		if !it.Separator {
			labels = append(labels, it.Label)
		}
	}
	return labels
}

// The app's items come first, in the system's language, and Shown hears the pet.
func TestAppAddsItsHooks(t *testing.T) {
	var shown []string
	app := nsgotest.Start(t, App(Options{Name: "x", Packs: packs(t), Setup: func(*core.Scope) Hooks {
		return Hooks{
			Shown: func(p *pet.Pack) { shown = append(shown, p.ID) },
			Tray:  func() []core.MenuItem { return []core.MenuItem{{Label: "Mine"}} },
		}
	}}), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop, Locale: "de-DE"}))
	if got := trayLabels(app); !slices.Equal(got, []string{"Mine", "Settings", "Quit"}) || !slices.Equal(shown, []string{"dot"}) {
		t.Fatalf("tray %v, shown %v", got, shown)
	}
	app = nsgotest.Start(t, App(Options{Packs: packs(t)}), nsgotest.Environment(core.Environment{OS: core.OSMacOS, Idiom: core.IdiomDesktop, Locale: "zh-Hans-CN"}))
	if got := trayLabels(app); !slices.Equal(got, []string{"设置", "退出"}) {
		t.Fatalf("Chinese tray %v", got)
	}
}

// An app's switch sits below checking for updates and changes what the app keeps.
func TestSettingsShowTheAppsSwitch(t *testing.T) {
	on := false
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return Settings(cx, Prefs{Packs: packs(t), Chosen: func() string { return "dot" }, Choose: func(string) {}, Labels: English,
			Switches: []Switch{{Label: "Sounds", TestID: "sounds", Checked: func() bool { return on }, OnChange: func(v bool) { on = v }}}})
	}, macOS)
	app.Press("id:page-General")
	app.Find("id:update")
	app.Press("id:sounds")
	if !on {
		t.Fatal("the switch changed nothing")
	}
}

// The place the user left the pet at is kept, and a broken one counts as none.
func TestPlaceIsKept(t *testing.T) {
	nsgotest.Start(t, func(cx *core.Scope) core.Node {
		if savedPlace(cx) != nil {
			t.Error("a place before any was saved")
		}
		savePlace(cx, core.Point{X: 12, Y: 34})
		if at := savedPlace(cx); at == nil || *at != (core.Point{X: 12, Y: 34}) {
			t.Errorf("kept %v", at)
		}
		save(cx, placeKey, "nonsense")
		if savedPlace(cx) != nil {
			t.Error("a broken place was used")
		}
		return core.View{}
	}, macOS)
}

func TestRunNeedsAPet(t *testing.T) {
	if Run(Options{}) == nil {
		t.Fatal("ran without a pet")
	}
}
