### Added

- Add package `petapp`, a ready-made pet app with a tray and settings, for apps that bring their own pets.
- Play sprite sheets as clips, on every platform and without GStreamer plugins or libvpx.
- Let a host's state hold a clip for as long as it lasts, hear clicks and keep the pet's place.
- Load pets of sprite sheets from an `embed.FS`, play a state's clip only once, and name the pet for screen readers.
- Let a pet of sprite sheets take clicks exactly where it is drawn, on macOS and Windows.
- Bring the pet back onto a screen when the one it stood on goes away.

### Changed

- Use less CPU while the pointer is far from the pet.
- Breaking: Move the engine module to `github.com/nsgo-dev/nsgo-pet/pet`, following the repository's new name.

### Fixed

- Keep the pet under the pointer while it is dragged quickly.
