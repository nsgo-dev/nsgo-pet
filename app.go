// Command nsgo-pet is a desktop pet on NSGo whose pet can be switched: each pet in resources/pets lives in a transparent window above the other windows and plays its clips by its own rules, in Big Blue Fish's format. It is package petapp with this app's pets, words and usage statistics.
package main

import (
	_ "embed"
	"log"

	"github.com/nsgo-dev/nsgo-pet/pet"
	"github.com/nsgo-dev/nsgo-pet/pet/petapp"
	"github.com/nsgo-dev/nsgo/core"
)

func main() {
	packs, err := LoadPacks()
	if err != nil {
		log.Fatal(err)
	}
	if err := petapp.Run(options(packs)); err != nil {
		log.Fatal(err)
	}
}

// trayIcon is NSGo-chan's hooded head in silhouette, a template the menu bar colors; assets/Tray.svg is its source.
//
//go:embed assets/Tray.png
var trayIcon []byte

// options are the app's, over packs.
func options(packs []*pet.Pack) petapp.Options {
	return petapp.Options{
		Name: "nsgo-pet", Packs: packs, TrayIcon: trayIcon, Labels: &petapp.Chinese,
		Setup: func(cx *core.Scope) petapp.Hooks {
			stats := core.NewSignal(cx, statsOn(cx))
			return petapp.Hooks{
				Shown:    statsReporter(cx, stats.GetUntracked),
				Switches: []petapp.Switch{statsSwitch(cx, stats)},
			}
		},
	}
}

// statsSwitch turns the usage statistics on and off.
func statsSwitch(cx *core.Scope, stats *core.Signal[bool]) petapp.Switch {
	return petapp.Switch{Label: "发送匿名使用统计", TestID: "stats", Checked: stats.Get, OnChange: func(on bool) {
		setStatsOn(cx, on)
		stats.Set(on)
	}}
}
