---
title: Embedding the engine
description: Add a desktop pet to your own NSGo app, in your layout or in a window of its own.
group: Developers
order: 30
---

The pet engine behind nsgo-pet is a Go module any [NSGo](https://github.com/nsgo-dev/nsgo) app can import: the pack format, the rules that choose clips and the view that plays them. It ships no pets; your app brings its own packs, each under its own license.

## Add the module

```sh
go get github.com/nsgo-dev/nsgo-pet/pet@main
```

## Bring a pack

A pet is a [pack](packs.md): a folder of clips and rules, with no code. Make your own, or ship one of [nsgo-pet's pets](pets.md) by copying its folder from [`resources/pets/`](https://github.com/nsgo-dev/nsgo-pet/tree/main/resources/pets) into your app's `resources/pets/`, keeping its `NOTICE.md` and its license.

Embed the packs' manifests and rules, and the engine plays their clips from your app's resources. Packs in a directory load with `pet.LoadDir(dir)` instead. A pack that fails to load is left out and named in the error:

```go
//go:embed resources/pets/*/pet.json resources/pets/*/animations.json
var petFiles embed.FS

func loadPacks() ([]*pet.Pack, error) {
	pets, _ := fs.Sub(petFiles, "resources/pets")
	return pet.Load(pets, "asset:pets")
}
```

On Windows, whose NSGo player refuses clips with alpha, the engine decodes the WebM clips itself with libvpx, which your app ships: copy `libvpx-1.dll` and `libwinpthread-1.dll` from nsgo-pet's [`resources/windows/`](https://github.com/nsgo-dev/nsgo-pet/tree/main/resources/windows) into your app's `resources/windows/`, with their licenses.

## Make a pet app

For an app that is a pet, `petapp` is all of it: the pet's window, a tray icon, and a settings window that switches pets and checks for updates, in Chinese or English.

```go
func main() {
	packs, err := loadPacks()
	if err != nil {
		log.Fatal(err)
	}
	if err := petapp.Run(petapp.Options{Name: "My Pet", Packs: packs, TrayIcon: trayIcon}); err != nil {
		log.Fatal(err)
	}
}
```

`Options.Setup` adds the app's own tray items, settings switches and state, `Labels` its own words, and `RememberPlace` opens the pet where the user left it. [`examples/minimal`](https://github.com/nsgo-dev/nsgo-pet/tree/main/examples/minimal) is a whole app; nsgo-pet itself is another.

## Show a pet in your app

As a view in your own layout:

```go
func Sidebar(cx *core.Scope) core.Node {
	p := pet.New(cx, packs[0], pet.Options{Menu: menu})
	cx.Post(p.Start)
	return p.View()
}
```

Or floating on the desktop in a window of its own, which its walks and drags move:

```go
desktop.OpenWindow(cx, pet.WindowOptions(pack), func(cx *core.Scope) core.Node {
	p := pet.New(cx, pack, pet.Options{Window: true, Menu: menu})
	cx.Post(p.Start)
	return p.View()
})
```

A pet in a view has no window to move, so it plays its walking clips in place and dangles where it is.

To preview a pack, such as in a list to choose a pet from, loop one of its clips with `pet.ClipView`, which plays it as the pet would on each platform, Windows included:

```go
pet.ClipView{Pack: pack, Clip: pack.Clips.Idle, Class: "size-24"}
```

## Make it react to your app

Your app owns the windows, menus and lifecycle: the engine opens no tray, checks for no updates, stores nothing and never quits. Drive the pet from your app's state instead:

| Call | Does |
| --- | --- |
| `Act` | Plays an event now |
| `Play(id)` | Plays a clip by ID, such as one for your app's running, waiting or done state |
| `PlaceAtCorner`, `PlaceAt(point)` | Moves the pet's own window to the bottom right of the screen, or to a point |
| `Leave(done)` | Plays the exit clip, then calls `done`, where you close the pet's window or view |

To have the pet stand for a state for as long as it lasts, name the state's clip in `Options.State`. The pet changes at once as the signals it reads do, and goes back to its idles and events on `""`:

```go
pet.Options{
	State: func() string {
		switch {
		case failed.Get():
			return "failed"
		case running.Get():
			return "working"
		}
		return ""
	},
	OnPress: openMyApp,
}
```

A clip whose rule has `Once` plays a single time for its state and then holds still, such as a cheer for a finished build.

`Place` and `OnPlace` open the pet's window where the user left it, and `Label` names the pet for assistive technology.

To keep the pets out of some of your app's builds, such as those for phones, embed them in Go files with a build constraint instead of the app's resources, and load them with an empty base. This takes packs of [sprite sheets](packs.md#sprite-sheets) only:

```go
//go:embed all:pets
var files embed.FS

pets, err := fs.Sub(files, "pets")
if err != nil {
	return nil, err
}
return pet.Load(pets, "")
```

To have the pet's clips follow what the user is doing in your app, rather than which app is in front, pass `Options.Context`:

```go
pet.Options{
	Context: func() pet.Context { return pet.Context{Working: busy.Get()} },
}
```

## Licenses

The engine is MIT; no pack is. Ship each pack's license with it, and keep in mind that a pack under a non-commercial license, such as NSGo-chan's or Big Blue Fish's, makes the build that includes it non-commercial.
