package pet

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"time"
)

// Rule is one clip and when it plays, as Big Blue Fish's animations.json describes it.
type Rule struct {
	ID             string   `json:"Id"`
	File           string   `json:"File"`
	Pool           string   `json:"Pool"`
	Weight         float64  `json:"Weight"`
	NightOnly      bool     `json:"NightOnly"`
	SeasonOnly     string   `json:"SeasonOnly"`
	SummerWeight   *float64 `json:"SummerWeight"`
	WinterWeight   *float64 `json:"WinterWeight"`
	MorningWeight  *float64 `json:"MorningWeight"`
	Meal           string   `json:"Meal"`
	MealBoost      float64  `json:"MealBoost"`
	Festival       string   `json:"Festival"`
	RadiusDays     float64  `json:"RadiusDays"`
	FestivalMode   string   `json:"FestivalMode"`
	FestivalWeight float64  `json:"FestivalWeight"`
	WorkKind       string   `json:"WorkKind"`
	WorkWeight     float64  `json:"WorkWeight"`
	MoveKind       string   `json:"MoveKind"`
	HourParity     int      `json:"HourParity"`
	// Frames makes the clip a sprite sheet of that many frames side by side in File, an image in the pack's sheets directory, instead of a video. Each frame shows for FrameMs milliseconds; the frames play Repeat times, once when 0, and then the first is held for RestMs. Still is the frame shown instead where the user asked for less motion.
	Frames  int `json:"Frames"`
	FrameMs int `json:"FrameMs"`
	RestMs  int `json:"RestMs"`
	Repeat  int `json:"Repeat"`
	Still   int `json:"Still"`
	// Once has the clip play a single time where it stands for the host's state, and then hold the frame it ends on, a sheet's first or a video's last, for as long as the state lasts.
	Once bool `json:"Once"`
}

// Context is what weights depend on besides the rules: the local time and what the user is doing.
type Context struct {
	Now     time.Time
	Coding  bool
	Working bool
}

// Policy chooses a pet's clips by pool and weight, a port of Big Blue Fish's CompanionAnimationPolicy.
type Policy struct {
	Rules    []Rule
	byID     map[string]Rule
	byPool   map[string][]int
	indexed  bool
	hasSheet bool
	hasVideo bool
}

// NewPolicy reads a pet's animations.json.
func NewPolicy(data []byte) (*Policy, error) {
	var rules []Rule
	if err := json.Unmarshal(data, &rules); err != nil {
		return nil, fmt.Errorf("animations.json: %w", err)
	}
	p := &Policy{
		Rules:   rules,
		byID:    make(map[string]Rule, len(rules)),
		byPool:  make(map[string][]int, 8),
		indexed: true,
	}
	for i, r := range rules {
		if _, dup := p.byID[r.ID]; dup {
			return nil, fmt.Errorf("animations.json: %q twice", r.ID)
		}
		if err := r.checkSheet(); err != nil {
			return nil, err
		}
		p.byID[r.ID] = r
		p.byPool[r.Pool] = append(p.byPool[r.Pool], i)
		if r.sheet() {
			p.hasSheet = true
		} else {
			p.hasVideo = true
		}
	}
	return p, nil
}

func (p *Policy) hasSheets() bool {
	if p.indexed {
		return p.hasSheet
	}
	for i := range p.Rules {
		if p.Rules[i].sheet() {
			return true
		}
	}
	return false
}

func (p *Policy) hasVideos() bool {
	if p.indexed {
		return p.hasVideo
	}
	for i := range p.Rules {
		if !p.Rules[i].sheet() {
			return true
		}
	}
	return false
}

// Find returns the rule named id, the zero Rule when there is none.
func (p *Policy) Find(id string) Rule { return p.byID[id] }

// Season is the northern season of t's month.
func Season(t time.Time) string { return seasonOf(t.Month()) }

func seasonOf(m time.Month) string {
	switch {
	case m >= 3 && m <= 5:
		return "Spring"
	case m >= 6 && m <= 8:
		return "Summer"
	case m >= 9 && m <= 11:
		return "Autumn"
	}
	return "Winter"
}

// Meal hours, Big Blue Fish's defaults.
const (
	breakfastHour = 8
	lunchHour     = 12
	dinnerHour    = 18
)

// evalContext holds the decomposed calendar and clock values of a Context so
// Choose computes them once across all rules in a pool.
type evalContext struct {
	year        int
	hour, min   int
	season      string
	minuteOfDay float64
	todayDays   int64
	coding      bool
	working     bool
}

func newEvalContext(c Context) evalContext {
	t := c.Now
	y, m, d := t.Date()
	hour, min, sec := t.Clock()
	return evalContext{
		year:        y,
		hour:        hour,
		min:         min,
		season:      seasonOf(m),
		minuteOfDay: float64(hour*60+min) + float64(sec)/60,
		todayDays:   daysFromCivil(y, int(m), d),
		coding:      c.Coding,
		working:     c.Working,
	}
}

// nearHourMinutes reports whether minuteOfDay is within an hour of hour o'clock, across midnight too.
func nearHourMinutes(minuteOfDay float64, hour int) bool {
	minutes := math.Abs(minuteOfDay - float64(hour*60))
	return min(minutes, 1440-minutes) <= 60
}

func atMealAt(meal string, minuteOfDay float64) bool {
	switch meal {
	case "Breakfast":
		return nearHourMinutes(minuteOfDay, breakfastHour)
	case "Lunch":
		return nearHourMinutes(minuteOfDay, lunchHour)
	case "Dinner":
		return nearHourMinutes(minuteOfDay, dinnerHour)
	case "Any":
		return nearHourMinutes(minuteOfDay, breakfastHour) || nearHourMinutes(minuteOfDay, lunchHour) || nearHourMinutes(minuteOfDay, dinnerHour)
	}
	return false
}

// Weight is how likely r is against the other clips of its pool at c, 0 when it may not play.
func (p *Policy) Weight(r Rule, c Context) float64 {
	ec := newEvalContext(c)
	return weightRule(&r, &ec)
}

func weightRule(r *Rule, ec *evalContext) float64 {
	if r.Pool == "Disabled" || r.NightOnly && ec.hour >= 8 && ec.hour < 23 ||
		r.SeasonOnly != "" && r.SeasonOnly != ec.season ||
		r.MoveKind != "" && (ec.min < 5 || ec.min >= 55 || ec.hour%2 != r.HourParity) {
		return 0
	}
	w := r.Weight
	if ec.season == "Summer" && r.SummerWeight != nil {
		w = *r.SummerWeight
	}
	if ec.season == "Winter" && r.WinterWeight != nil {
		w = *r.WinterWeight
	}
	if ec.hour >= 8 && ec.hour < 11 && r.MorningWeight != nil {
		w = *r.MorningWeight
	}
	mealEligible := true
	if r.Festival != "" {
		d := festivalDistanceDays(ec.todayDays, ec.year, r.Festival)
		if r.FestivalMode == "Triangle" {
			w += (r.FestivalWeight - w) * max(0, 1-d/r.RadiusDays)
		} else {
			mealEligible = d <= r.RadiusDays
			if mealEligible {
				w = r.FestivalWeight
			}
		}
	}
	if mealEligible && r.Meal != "" && atMealAt(r.Meal, ec.minuteOfDay) {
		w += r.MealBoost
	}
	if r.WorkKind == "Working" && ec.working || r.WorkKind == "Coding" && ec.coding {
		w = r.WorkWeight
	}
	return max(0, w)
}

// Choose picks a clip of pool by weight; ok is false when none may play.
func (p *Policy) Choose(pool string, c Context, rnd *rand.Rand) (r Rule, ok bool) {
	type entry struct {
		idx int
		w   float64
	}
	var stack [128]entry
	all := stack[:0]
	ec := newEvalContext(c)
	sum := 0.0
	if p.indexed {
		indices := p.byPool[pool]
		if len(indices) == 0 {
			return Rule{}, false
		}
		for _, idx := range indices {
			if w := weightRule(&p.Rules[idx], &ec); w > 0 {
				all = append(all, entry{idx, w})
				sum += w
			}
		}
	} else {
		for i := range p.Rules {
			if p.Rules[i].Pool != pool {
				continue
			}
			if w := weightRule(&p.Rules[i], &ec); w > 0 {
				all = append(all, entry{i, w})
				sum += w
			}
		}
	}
	if len(all) == 0 {
		return Rule{}, false
	}
	point := rnd.Float64() * sum
	for _, e := range all {
		if point -= e.w; point < 0 {
			return p.Rules[e.idx], true
		}
	}
	return p.Rules[all[len(all)-1].idx], true
}

// daysFromCivil returns the number of days since 1970-01-01 for a Gregorian
// calendar date (Howard Hinnant's algorithm).
func daysFromCivil(y, m, d int) int64 {
	if m <= 2 {
		y--
	}
	var era int
	if y >= 0 {
		era = y / 400
	} else {
		era = (y - 399) / 400
	}
	yoe := uint(y - era*400)
	var mp uint
	if m > 2 {
		mp = uint(m - 3)
	} else {
		mp = uint(m + 9)
	}
	doy := (153*mp+2)/5 + uint(d) - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return int64(era)*146097 + int64(doe) - 719468
}

// festivalDistanceDays is how many days todayDays (in year) is from the nearest
// day of festival, from last year's to next year's. The lunar festivals (Spring
// Festival, Lantern, Dragon Boat, Qixi, Mid-Autumn, Laba) need a Chinese
// lunisolar calendar this port does not have yet, so they are infinitely far
// and their clips keep their plain weight.
func festivalDistanceDays(todayDays int64, year int, festival string) float64 {
	var best int64 = 1<<63 - 1
	check := func(m, d int) {
		for y := year - 1; y <= year+1; y++ {
			diff := todayDays - daysFromCivil(y, m, d)
			if diff < 0 {
				diff = -diff
			}
			if diff < best {
				best = diff
			}
		}
	}
	switch festival {
	case "Christmas":
		check(int(time.December), 25)
	case "Halloween":
		check(int(time.October), 31)
	case "ValentineOrMay20":
		check(int(time.February), 14)
		check(int(time.May), 20)
	default:
		return math.Inf(1)
	}
	return float64(best)
}
