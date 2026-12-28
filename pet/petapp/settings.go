package petapp

import (
	"github.com/nsgo-dev/nsgo-pet/pet"
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/updater"
)

// Prefs are what the settings show and change, the app's state.
type Prefs struct {
	Packs []*pet.Pack
	// Chosen is the ID of the pet that shows, which Choose changes.
	Chosen   func() string
	Choose   func(id string)
	Switches []Switch
	Labels   Labels
}

// Switch is a setting of the app's own that is on or off.
type Switch struct {
	Label    string
	TestID   string
	Checked  func() bool
	OnChange func(on bool)
}

// petSection is pets listed under a group's name, or under none.
type petSection struct {
	Group string
	Packs []*pet.Pack
}

// petSections lists packs by group, the ungrouped first and each group after in the order packs has them.
func petSections(packs []*pet.Pack) []petSection {
	sections := make([]petSection, 1, 4)
	var groups map[string]int
	for _, pk := range packs {
		if pk.Group == "" {
			sections[0].Packs = append(sections[0].Packs, pk)
			continue
		}
		if groups == nil {
			groups = make(map[string]int, 4)
		}
		i, ok := groups[pk.Group]
		if !ok {
			i = len(sections)
			groups[pk.Group] = i
			sections = append(sections, petSection{Group: pk.Group})
		}
		sections[i].Packs = append(sections[i].Packs, pk)
	}
	if len(sections[0].Packs) == 0 {
		sections = sections[1:]
	}
	return sections
}

// titleBarHeight is the height of the settings' own title bar, which holds the pages' tabs.
const titleBarHeight = 52

// Settings is the settings window: a title bar of its own with a tab for each page, the pets in a grid, each choosing itself as pressed, then checking for updates and the app's switches. App opens it from the tray; an app with a window of its own shows it there.
func Settings(cx *core.Scope, prefs Prefs) core.Node {
	desktop.SetTitleBar(cx, desktop.TitleBarHidden, titleBarHeight)
	pages := []string{prefs.Labels.Pets, prefs.Labels.General}
	page := core.NewSignal(cx, 0)

	var tabs []core.Node
	for i, title := range pages {
		tabs = append(tabs, base.Button{Label: title, TestID: "page-" + title,
			Selected: func() bool { return page.Get() == i },
			OnPress:  func(core.PressEvent) { page.Set(i) },
			Class:    "h-7 px-3 justify-center rounded-md hover:bg-black/5 selected:bg-black/10 dark:hover:bg-white/5 dark:selected:bg-white/10",
			Children: []core.Node{core.Text{Class: "text-sm text-neutral-900 dark:text-neutral-100", Content: title}}})
	}
	bar := core.View{Class: "h-[52px] shrink-0 flex-row items-center justify-center gap-1 border-b border-black/10 dark:border-white/10",
		Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOn},
		StyleFunc: func() core.Style {
			// Clear of the window's controls, alike on both sides to keep the tabs centered.
			e := desktop.TitleBar(cx)
			side := max(e.Left, e.Right)
			return core.Style{Padding: core.Edges{Left: side, Right: side}}
		},
		Children: tabs}

	return core.View{Class: "flex-1 bg-white dark:bg-neutral-900", Children: []core.Node{
		bar,
		core.Dynamic(func(cx *core.Scope) core.Node {
			if page.Get() == 0 {
				return petGrid(cx, prefs)
			}
			return general(cx, prefs)
		}),
	}}
}

// petGrid shows every pet idling, by group, the chosen one outlined; a press chooses a pet.
func petGrid(cx *core.Scope, prefs Prefs) core.Node {
	var sections []core.Node
	for _, s := range petSections(prefs.Packs) {
		var cards []core.Node
		for _, pk := range s.Packs {
			cards = append(cards, base.Button{Label: pk.Name, TestID: "pet-" + pk.ID,
				Selected: func() bool { return prefs.Chosen() == pk.ID },
				OnPress:  func(core.PressEvent) { prefs.Choose(pk.ID) },
				Class: "w-[128px] p-2 gap-1 items-center rounded-lg border-2 border-transparent bg-black/[0.04] dark:bg-white/[0.05] " +
					"hover:bg-black/[0.07] dark:hover:bg-white/[0.08] selected:border-blue-500",
				Children: []core.Node{
					pet.ClipView{Pack: pk, Clip: pk.Clips.Idle, TestID: "clip-" + pk.ID, Class: "size-24"},
					core.Text{Class: "text-sm text-neutral-900 dark:text-neutral-100", Content: pk.Name, MaxLines: 1},
				}})
		}
		var children []core.Node
		if s.Group != "" {
			children = append(children, core.Text{Class: "text-xs font-medium text-neutral-500", Content: s.Group})
		}
		children = append(children, core.View{Class: "flex-row flex-wrap gap-3", Children: cards})
		sections = append(sections, core.View{Class: "gap-2", Children: children})
	}
	return core.Scroll{Class: "flex-1", Children: []core.Node{core.View{Class: "p-4 gap-4", Children: sections}}}
}

// general is checking for updates and the app's switches.
func general(cx *core.Scope, prefs Prefs) core.Node {
	row := "flex-row items-center justify-between gap-3 min-h-11 px-3"
	line := " border-b border-black/10 dark:border-white/10"
	label := func(text string) core.Node {
		return core.Text{Class: "text-sm text-neutral-900 dark:text-neutral-100", Content: text}
	}
	class := func(i int) string {
		if i < len(prefs.Switches) {
			return row + line
		}
		return row
	}
	rows := []core.Node{core.View{Class: class(0), Children: []core.Node{
		label(prefs.Labels.CheckForUpdates),
		base.Button{TestID: "update", Label: prefs.Labels.Check, OnPress: func(core.PressEvent) { updater.Check(cx) },
			Class:    "px-3 h-7 justify-center rounded-md bg-blue-500 active:bg-blue-600",
			Children: []core.Node{core.Text{Class: "text-sm text-white", Content: prefs.Labels.Check}}},
	}}}
	for i, sw := range prefs.Switches {
		rows = append(rows, core.View{Class: class(i + 1), Children: []core.Node{
			label(sw.Label),
			base.Switch{TestID: sw.TestID, Label: sw.Label, Checked: sw.Checked, OnChange: sw.OnChange,
				TrackClass: "flex-row w-10 h-6 rounded-full bg-neutral-300 dark:bg-neutral-600 checked:bg-blue-500 checked:justify-end",
				ThumbClass: "size-5 m-0.5 rounded-full bg-white"},
		}})
	}
	return core.View{Class: "flex-1 p-4", Children: []core.Node{
		core.View{Class: "rounded-lg bg-black/[0.04] dark:bg-white/[0.05]", Children: rows},
	}}
}
