// Command minimal is the smallest desktop pet app on package petapp: one pet of sprite sheets, whose tray menu tells it the app is busy.
package main

import (
	"embed"
	"io/fs"
	"log"

	"github.com/nsgo-dev/nsgo-pet/pet"
	"github.com/nsgo-dev/nsgo-pet/pet/petapp"
	"github.com/nsgo-dev/nsgo/core"
)

//go:embed resources/pets/*/*.json
var petFiles embed.FS

//go:embed tray.png
var trayIcon []byte

func main() {
	packs, err := loadPacks()
	if err != nil {
		log.Fatal(err)
	}
	if err := petapp.Run(options(packs)); err != nil {
		log.Fatal(err)
	}
}

func loadPacks() ([]*pet.Pack, error) {
	pets, err := fs.Sub(petFiles, "resources/pets")
	if err != nil {
		return nil, err
	}
	return pet.Load(pets, "asset:pets")
}

func options(packs []*pet.Pack) petapp.Options {
	return petapp.Options{Name: "Dot", Packs: packs, TrayIcon: trayIcon, RememberPlace: true, Setup: func(cx *core.Scope) petapp.Hooks {
		busy := core.NewSignal(cx, false)
		return petapp.Hooks{
			State: func() string {
				if busy.Get() {
					return "busy"
				}
				return ""
			},
			Tray: func() []core.MenuItem {
				return []core.MenuItem{{Label: "Busy", Checked: busy.Get(), OnSelect: func() { busy.Set(!busy.GetUntracked()) }}}
			},
		}
	}}
}
