package pet

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/segmentio/encoding/json"
)

// Pack is one pet: its manifest (pet.json) and its clip rules (animations.json, in Big Blue Fish's format).
type Pack struct {
	// ID is the pet's directory.
	ID   string `json:"-"`
	Name string `json:"name"`
	// Group is the submenu the pet is listed in, empty for the top of the list.
	Group  string      `json:"group"`
	Width  core.Points `json:"width"`
	Height core.Points `json:"height"`
	// Body is where the pet's body is in its clips, in percent of the frame: only there does the pet take the pointer. A pack of sheets that gives none takes it where its sheets are painted.
	Body struct {
		Left, Top, Width, Height float32
	} `json:"body"`
	EventSeconds int `json:"eventSeconds"`
	// Clips are the clips the pet plays by name.
	Clips struct {
		Greeting  string `json:"greeting"`
		Exit      string `json:"exit"`
		Drag      string `json:"drag"`
		Idle      string `json:"idle"`
		Daily     string `json:"daily"`
		DailyHour int    `json:"dailyHour"`
	} `json:"clips"`
	Source  string `json:"source"`
	License string `json:"license"`

	// Base is where the pet's sheets, mov and webm directories play from: an "asset:" path in the app's resources or a file path.
	Base   string  `json:"-"`
	Policy *Policy `json:"-"`

	// art holds the sheets of a pack without a Base, nil for one that plays from its Base.
	art      fs.FS
	artCache *sheetCache
}

type sheetEntry struct {
	name string
	data []byte
}

type sheetSnap struct {
	entries []sheetEntry
	byName  map[string][]byte
}

type sheetCache struct {
	snap atomic.Pointer[sheetSnap]
	mu   sync.Mutex
}

// Load reads every pet in fsys, each a directory at its top holding pet.json and animations.json, in the order of their IDs; base is where fsys's directories play from, such as "asset:pets" for resources/pets. With an empty base the pets play from fsys itself, such as an embed.FS that only some of the app's builds carry; their clips are then all sheets, as a video needs a path to play from. A pet that fails to load is left out, and the error names each one; the error is nil when every pet loads, and says so when none does.
func Load(fsys fs.FS, base string) ([]*Pack, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	packs := make([]*Pack, 0, len(entries))
	var errs []error
	for _, e := range entries {
		dir := e.Name()
		if !e.IsDir() {
			if e.Type()&fs.ModeSymlink == 0 {
				continue
			}
			info, err := fs.Stat(fsys, dir)
			if err != nil || !info.IsDir() {
				continue
			}
		}
		manifest, err := fs.ReadFile(fsys, dir+"/pet.json")
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			errs = append(errs, fmt.Errorf("%s: %w", dir, err))
			continue
		}
		p, err := loadPackWithManifest(fsys, dir, manifest)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", dir, err))
			continue
		}
		if base == "" {
			if p.art, err = sheets(fsys, dir, p.Policy); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", dir, err))
				continue
			}
			p.artCache = &sheetCache{}
		} else {
			p.Base = base + "/" + dir
		}
		packs = append(packs, p)
	}
	if len(packs) == 0 {
		errs = append(errs, errors.New("no pets"))
	}
	return packs, errors.Join(errs...)
}

// LoadDir reads every pet in the directory dir, as Load does, playing their clips from its files.
func LoadDir(dir string) ([]*Pack, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	return Load(os.DirFS(abs), filepath.ToSlash(abs))
}

// painted reports whether the pet takes the pointer by its sheets' pixels rather than in a body.
func (p *Pack) painted() bool {
	return (p.Body.Width <= 0 || p.Body.Height <= 0) && !p.Policy.hasVideos()
}

// sheets is the directory dir keeps its clips in, once every one of them is there and a sheet.
func sheets(fsys fs.FS, dir string, policy *Policy) (fs.FS, error) {
	art, err := fs.Sub(fsys, dir+"/sheets")
	if err != nil {
		return nil, err
	}
	var seen map[string]struct{}
	if len(policy.Rules) > 1 {
		seen = make(map[string]struct{}, len(policy.Rules))
	}
	for _, r := range policy.Rules {
		if !r.sheet() {
			return nil, fmt.Errorf("animations.json: %q is a video, which needs a base to play from", r.ID)
		}
		if seen != nil {
			if _, ok := seen[r.File]; ok {
				continue
			}
			seen[r.File] = struct{}{}
		}
		if _, err := fs.Stat(art, r.File); err != nil {
			return nil, err
		}
	}
	return art, nil
}

func loadPackWithManifest(fsys fs.FS, dir string, data []byte) (*Pack, error) {
	p := &Pack{ID: dir}
	if err := json.Unmarshal(data, p); err != nil {
		return nil, fmt.Errorf("pet.json: %w", err)
	}
	rules, err := fs.ReadFile(fsys, dir+"/animations.json")
	if err != nil {
		return nil, err
	}
	if p.Policy, err = NewPolicy(rules); err != nil {
		return nil, err
	}
	if err := p.Check(); err != nil {
		return nil, err
	}
	return p, nil
}

// Check reports a manifest the pet cannot run with.
func (p *Pack) Check() error {
	if p.Width <= 0 || p.Height <= 0 {
		return fmt.Errorf("pet.json: width and height must be positive")
	}
	for _, id := range [4]string{p.Clips.Greeting, p.Clips.Exit, p.Clips.Drag, p.Clips.Idle} {
		if p.Policy.Find(id).ID != id || id == "" {
			return fmt.Errorf("pet.json names clip %q, which animations.json lacks", id)
		}
	}
	if p.Clips.Daily != "" && p.Policy.Find(p.Clips.Daily).ID == "" {
		return fmt.Errorf("pet.json names daily clip %q, which animations.json lacks", p.Clips.Daily)
	}
	return nil
}
