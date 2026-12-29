// Package petapp is a whole desktop pet app around the engine, package pet: the pet's window, a tray icon and a settings window where the user chooses a pet and checks for updates. An app brings its packs and its tray icon; one that wants the pet alone, in a window or a view of its own, uses package pet.
package petapp

import (
	"errors"
	"log"
	"slices"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo-pet/pet"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/segmentio/encoding/json"
)

// Options are what an app brings.
type Options struct {
	// Name is the tray icon's tooltip.
	Name string
	// Packs are the pets to choose from, at least one, the default first.
	Packs []*pet.Pack
	// TrayIcon is a PNG, used as a template, which the menu bar colors from its opacity.
	TrayIcon []byte
	// Labels are the app's words; nil follows the system's language, Chinese or English.
	Labels *Labels
	// RememberPlace opens the pet where the user left it instead of in the corner.
	RememberPlace bool
	// Setup runs once in the app's scope and returns what the app adds; nil adds nothing.
	Setup func(cx *core.Scope) Hooks
}

// Hooks are what an app adds to the pet, each of them optional.
type Hooks struct {
	// Switches are settings of the app's own, below checking for updates.
	Switches []Switch
	// Shown hears each pet as it shows: the first, and every one the user chooses.
	Shown func(*pet.Pack)
	// Tray are menu items above the settings in the tray's menu.
	Tray func() []core.MenuItem
	// Menu, Context, State and OnPress are the pet's, as pet.Options has them.
	Menu    func() []core.MenuItem
	Context func() pet.Context
	State   func() string
	OnPress func()
}

// The storage keys of the pet the user chose last and of where they left it.
const (
	petKey   = "pet"
	placeKey = "place"
)

// Run runs the app until the user quits it; it returns an error without starting one that has no pets.
func Run(opts Options) error {
	if len(opts.Packs) == 0 {
		return errors.New("petapp: no pets")
	}
	first := opts.Packs[0]
	nsgo.Run(App(opts), nsgo.WindowSize(first.Width, first.Height), nsgo.WindowTransparent(), nsgo.WindowNoShadow(), nsgo.SkipTaskbar(), nsgo.HideDock())
	return nil
}

// App is the root of the pet's window, for an app that calls nsgo.Run itself, as Run does, or a test.
func App(opts Options) func(cx *core.Scope) core.Node {
	return func(cx *core.Scope) core.Node {
		var hooks Hooks
		if opts.Setup != nil {
			hooks = opts.Setup(cx)
		}
		find := func(id string) *pet.Pack {
			if i := slices.IndexFunc(opts.Packs, func(p *pet.Pack) bool { return p.ID == id }); i >= 0 {
				return opts.Packs[i]
			}
			return opts.Packs[0]
		}
		saved, _ := cx.Storage().GetItem(petKey)
		chosen := core.NewSignal(cx, find(saved).ID)
		labels := func() Labels {
			if opts.Labels != nil {
				return *opts.Labels
			}
			return systemLabels(cx)
		}
		prefs := Prefs{
			Packs:    opts.Packs,
			Chosen:   chosen.Get,
			Switches: hooks.Switches,
			Choose: func(id string) {
				if id == chosen.GetUntracked() {
					return
				}
				save(cx, petKey, id)
				chosen.Set(id)
			},
		}
		settings := func() {
			prefs.Labels = core.Untracked(cx, labels)
			desktop.OpenWindow(cx, desktop.WindowOptions{Title: prefs.Labels.Settings, Width: 620, Height: 500, Key: "settings",
				Constraints: desktop.WindowConstraints{NoResize: true, NoMinimize: true}},
				func(cx *core.Scope) core.Node { return Settings(cx, prefs) })
		}
		var current *pet.Pet
		quit := func() {
			if current == nil {
				cx.Quit()
				return
			}
			current.Leave(cx.Quit)
		}
		desktop.NewTray(cx, desktop.TrayOptions{Icon: opts.TrayIcon, Template: true, Tooltip: opts.Name, Menu: func() []core.MenuItem {
			var items []core.MenuItem
			if hooks.Tray != nil {
				items = hooks.Tray()
			}
			if len(items) > 0 {
				items = append(slices.Clip(items), core.MenuItem{Separator: true})
			}
			return append(items, trayMenu(labels(), settings, quit)...)
		}})
		return core.Dynamic(func(cx *core.Scope) core.Node {
			pack := find(chosen.Get())
			if hooks.Shown != nil {
				// What the app reads there is no reason to open the pet again.
				cx.Untrack(func() { hooks.Shown(pack) })
			}
			petOpts := pet.Options{Window: true, Menu: hooks.Menu, Context: hooks.Context, State: hooks.State, OnPress: hooks.OnPress}
			if opts.RememberPlace {
				petOpts.Place = savedPlace(cx)
				petOpts.OnPlace = func(at core.Point) { savePlace(cx, at) }
			}
			p := pet.New(cx, pack, petOpts)
			current = p
			cx.Post(p.Start)
			return p.View()
		})
	}
}

func save(cx *core.Scope, key, value string) {
	if err := cx.Storage().SetItem(key, value); err != nil {
		log.Printf("saving %s: %v", key, err)
	}
}

func savePlace(cx *core.Scope, at core.Point) {
	data, err := json.Marshal(at)
	if err != nil {
		log.Printf("saving %s: %v", placeKey, err)
		return
	}
	save(cx, placeKey, string(data))
}

// savedPlace is where the user left the pet, nil before they moved it.
func savedPlace(cx *core.Scope) *core.Point {
	data, ok := cx.Storage().GetItem(placeKey)
	if !ok {
		return nil
	}
	var at core.Point
	if err := json.Unmarshal([]byte(data), &at); err != nil {
		log.Printf("reading %s: %v", placeKey, err)
		return nil
	}
	return &at
}

// trayMenu is the end of the tray icon's menu.
func trayMenu(labels Labels, settings, quit func()) []core.MenuItem {
	return []core.MenuItem{
		{Label: labels.Settings, Shortcut: "mod+,", OnSelect: settings},
		{Separator: true},
		{Label: labels.Quit, Shortcut: "mod+q", OnSelect: quit},
	}
}
