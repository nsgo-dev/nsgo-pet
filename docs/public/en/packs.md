---
title: Pet packs
description: The folder of clips and rules that makes a pet, with no code.
group: Developers
order: 40
---

A pack is a folder of clips and the rules that choose them, so a new pet for your app needs no code. Put each pack in a folder named after its ID, under your app's `resources/pets/` or the directory you load. [nsgo-pet's own packs](https://github.com/nsgo-dev/nsgo-pet/tree/main/resources/pets) are complete examples.

## Layout

| Path | What it is |
| --- | --- |
| `pet.json` | The pet's name, size, body and the clips it plays by name |
| `animations.json` | Every clip and when it plays, in [Big Blue Fish's format](https://github.com/Bai-Cute/big-blue-fish-desktop-pet/blob/75cd217568e713a7de8812f65dad7072798a8b70/code/BigBlueFish.Windows/assets/fish/animations.json) |
| `webm/<clip>.webm` | Each clip as VP9 with alpha, for Linux and Windows |
| `mov/<clip>.mov` | The same clip as HEVC with alpha, for macOS, whose player opens no WebM |
| `sheets/<clip>.png` | A sprite sheet, for a clip whose rule has `Frames`: PNG or WebP, on every platform |
| `NOTICE.md` | Where the pet comes from, its authors and its license |

Both clip forms exist because no single format with alpha plays on every platform's player. The engine picks the form by OS and never transcodes, so a pack's videos ship in both forms or not at all.

## pet.json

```json
{
  "name": "大蓝鱼",
  "width": 320,
  "height": 180,
  "body": { "left": 33, "top": 15, "width": 34, "height": 80 },
  "eventSeconds": 40,
  "clips": {
    "greeting": "女仆屈膝礼仪",
    "exit": "女仆屈膝礼仪",
    "drag": "被鼠标拖拽悬空反馈",
    "idle": "待机呼吸休闲",
    "daily": "晨间刷牙",
    "dailyHour": 23
  },
  "source": "https://github.com/PC2005-cloud/dsh-pet",
  "license": "Character CC BY-NC-SA 4.0 (non-commercial); see NOTICE.md"
}
```

`body` is a rectangle in percent of the frame. Only there does the pet take the pointer, so clicks elsewhere in a transparent window reach the window below. Leave it out in a pack of [sprite sheets](#sprite-sheets) to have the pet take the pointer exactly where it is drawn, on macOS and Windows. `clips` names the clips the pet plays outside the pools: on start, on leaving, while dragged, as the fallback idle, and once a day at `dailyHour`. A manifest naming a clip that `animations.json` lacks fails to load.

## animations.json

| Field | Meaning |
| --- | --- |
| `Pool` | `Idle` between events, `Event` every `eventSeconds`, `Click`, `Greeting`, `Daily`, `Drag`, or `Disabled` |
| `Weight` | How likely the clip is against the others of its pool; 0 never plays unless a condition raises it |
| `NightOnly`, `SeasonOnly`, `SummerWeight`, `WinterWeight`, `MorningWeight` | Time of day and season |
| `Meal`, `MealBoost` | A boost within an hour of 8:00, 12:00 or 18:00 |
| `Festival`, `RadiusDays`, `FestivalMode`, `FestivalWeight` | Weight near a Gregorian festival; lunar festivals keep their plain weight |
| `WorkKind`, `WorkWeight` | `Coding` or `Working`: what your app's `Context` says the user is doing |
| `MoveKind`, `HourParity` | `Run` or `Crab`: the pet walks 70 points and back, in a window of its own only |

`Disabled` clips never play by chance, but your app can still play them by ID, which is how it maps its own states onto clips.

## Sprite sheets

A clip can be an image of its frames side by side instead of two videos, which suits short, drawn motion: one small file plays everywhere, with no GStreamer plugins on Linux or libvpx on Windows. Give its rule these fields and put `File` in `sheets/`:

```json
{ "Id": "idle", "File": "idle.png", "Pool": "Idle", "Weight": 100, "Frames": 12, "FrameMs": 110, "RestMs": 3000 }
```

| Field | Meaning |
| --- | --- |
| `Frames` | How many frames the image holds, each of the pack's proportions |
| `FrameMs` | How long each frame shows |
| `Repeat` | How many times the frames play before the clip ends, once without it |
| `RestMs` | How long the first frame is held after them; a resting pet draws nothing |
| `Still` | The frame shown instead, counted from 0, where the user asked for less motion |
| `Once` | Whether a clip that [stands for a state](embedding.md) plays only once, for videos too |

Draw frames at twice the pack's size, and keep the image within 8192 pixels, the widest some graphics cards take. A pack can mix sheets and videos.

## Making clips

Clips need a transparent background. From PNG frames with alpha:

```sh
ffmpeg -framerate 24 -i frames/%04d.png -c:v libvpx-vp9 -pix_fmt yuva420p -b:v 0 -crf 32 webm/idle.webm
ffmpeg -c:v libvpx-vp9 -i webm/idle.webm -an -c:v hevc_videotoolbox -alpha_quality 0.75 -q:v 60 -tag:v hvc1 -pix_fmt bgra mov/idle.mov
```

nsgo-pet's converters in [`tools/`](https://github.com/nsgo-dev/nsgo-pet/tree/main/tools) write a whole pack, both clip forms and both JSON files; run them from a clone of nsgo-pet, with `go run ./tools/<tool> -h` for their flags.

| Tool | Input |
| --- | --- |
| `tools/codexpet` | A Codex sprite sheet of eight 192×208 rows, with optional seasonal outfits |
| `tools/framepet` | PNG frames and a JSON spec under `tools/framepet/pets/` |

## Licensing

Give each pack its license in `NOTICE.md` and `pet.json`'s `license`; the engine's MIT license covers no pack. An app that ships packs ships their licenses with them, and a pack under a non-commercial license, such as NSGo-chan's or Big Blue Fish's, makes the build that includes it non-commercial. Each of nsgo-pet's pets and its license is listed in [Pet licenses](pets.md).
