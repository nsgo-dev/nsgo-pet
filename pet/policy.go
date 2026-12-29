package pet

import (
	"bytes"
	"fmt"
	"math"
	"math/rand/v2"
	"time"

	"github.com/segmentio/encoding/json"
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

const (
	seasonNone uint8 = iota
	seasonSpring
	seasonSummer
	seasonAutumn
	seasonWinter
	seasonOther
)

const (
	festNone uint8 = iota
	festChristmas
	festHalloween
	festValentineOrMay20
	festUnknown
)

const (
	workWorking uint8 = 1 << iota
	workCoding
)

const (
	mealBreakfast uint8 = 1 << iota
	mealLunch
	mealDinner
)

const (
	ruleNightOnly uint16 = 1 << iota
	ruleSeasonOnly
	ruleHasMove
	ruleHasSummer
	ruleHasWinter
	ruleHasMorning
	ruleHasFestival
	ruleFestTriangle
	ruleHasMeal
	ruleHasWork
)

const (
	needClockMask = ruleNightOnly | ruleHasMove | ruleHasMorning | ruleHasMeal
	needDateMask  = ruleSeasonOnly | ruleHasSummer | ruleHasWinter | ruleHasFestival
)

// nightRule is a rule whose only dynamic condition is NightOnly.
type nightRule struct {
	weight float64
	slot   int32
}

// mealRule is a rule whose only dynamic condition is Meal.
type mealRule struct {
	activeW  float64
	delta    float64
	slot     int32
	mealMask uint8
}

// workRule is a rule whose only dynamic condition is WorkKind.
type workRule struct {
	activeW  float64
	delta    float64
	slot     int32
	workMask uint8
}

// compiledRule stores the pre-parsed dynamic conditions of a single Rule
// without strings or heap pointers.
type compiledRule struct {
	weight         float64
	summerWeight   float64
	winterWeight   float64
	morningWeight  float64
	mealBoost      float64
	radiusDays     float64
	festivalWeight float64
	workWeight     float64
	slot           int32
	hourParity     int16
	flags          uint16
	seasonOnly     uint8
	festKind       uint8
	mealMask       uint8
	workMask       uint8
}

type compiledPool struct {
	baseWeights []float64
	ruleIdx     []int32
	nightDyn    []nightRule
	mealDyn     []mealRule
	workDyn     []workRule
	dyn         []compiledRule
	staticSum   float64
	poolFlags   uint16
}

// Policy chooses a pet's clips by pool and weight, a port of Big Blue Fish's CompanionAnimationPolicy.
type Policy struct {
	Rules      []Rule
	byID       map[string]Rule
	byPool     map[string][]int
	idlePool   compiledPool
	eventPool  compiledPool
	clickPool  compiledPool
	otherPools map[string]*compiledPool
	indexed    bool
	compiled   bool
	hasSheet   bool
	hasVideo   bool
}

func compileRule(r *Rule) compiledRule {
	cr := compiledRule{
		weight:         r.Weight,
		mealBoost:      r.MealBoost,
		radiusDays:     r.RadiusDays,
		festivalWeight: r.FestivalWeight,
		workWeight:     r.WorkWeight,
	}
	if r.NightOnly {
		cr.flags |= ruleNightOnly
	}
	if r.SeasonOnly != "" {
		cr.flags |= ruleSeasonOnly
		switch r.SeasonOnly {
		case "Spring":
			cr.seasonOnly = seasonSpring
		case "Summer":
			cr.seasonOnly = seasonSummer
		case "Autumn":
			cr.seasonOnly = seasonAutumn
		case "Winter":
			cr.seasonOnly = seasonWinter
		default:
			cr.seasonOnly = seasonOther
		}
	}
	if r.MoveKind != "" {
		cr.flags |= ruleHasMove
		if r.HourParity == 0 || r.HourParity == 1 {
			cr.hourParity = int16(r.HourParity)
		} else {
			// Cannot match hour%2 (which is 0 or 1).
			cr.hourParity = -1
		}
	}
	if r.SummerWeight != nil {
		cr.flags |= ruleHasSummer
		cr.summerWeight = *r.SummerWeight
	}
	if r.WinterWeight != nil {
		cr.flags |= ruleHasWinter
		cr.winterWeight = *r.WinterWeight
	}
	if r.MorningWeight != nil {
		cr.flags |= ruleHasMorning
		cr.morningWeight = *r.MorningWeight
	}
	festUnknownNoMeal := false
	if r.Festival != "" {
		var festKind uint8
		switch r.Festival {
		case "Christmas":
			festKind = festChristmas
		case "Halloween":
			festKind = festHalloween
		case "ValentineOrMay20":
			festKind = festValentineOrMay20
		default:
			festKind = festUnknown
		}
		if festKind == festUnknown {
			if r.FestivalMode == "Triangle" {
				// For non-negative RadiusDays, max(0, 1 - +Inf/RadiusDays) is always 0.
				if r.RadiusDays < 0 {
					cr.flags |= ruleHasFestival | ruleFestTriangle
					cr.festKind = festUnknown
				}
			} else {
				// +Inf <= RadiusDays is always false, disabling FestivalWeight and Meal.
				festUnknownNoMeal = true
			}
		} else {
			cr.flags |= ruleHasFestival
			cr.festKind = festKind
			if r.FestivalMode == "Triangle" {
				cr.flags |= ruleFestTriangle
			}
		}
	}
	if !festUnknownNoMeal && r.Meal != "" {
		switch r.Meal {
		case "Breakfast":
			cr.flags |= ruleHasMeal
			cr.mealMask = mealBreakfast
		case "Lunch":
			cr.flags |= ruleHasMeal
			cr.mealMask = mealLunch
		case "Dinner":
			cr.flags |= ruleHasMeal
			cr.mealMask = mealDinner
		case "Any":
			cr.flags |= ruleHasMeal
			cr.mealMask = mealBreakfast | mealLunch | mealDinner
		}
	}
	switch r.WorkKind {
	case "Working":
		cr.flags |= ruleHasWork
		cr.workMask = workWorking
	case "Coding":
		cr.flags |= ruleHasWork
		cr.workMask = workCoding
	}
	if cr.flags == 0 && cr.weight < 0 {
		cr.weight = 0
	}
	return cr
}

type poolBuilder struct {
	baseWeights []float64
	ruleIdx     []int32
	nightDyn    []nightRule
	mealDyn     []mealRule
	workDyn     []workRule
	dyn         []compiledRule
	staticSum   float64
	flags       uint16
}

func (b *poolBuilder) initBuf(w []float64, idx []int32) {
	b.baseWeights = w
	b.ruleIdx = idx
}

func (b *poolBuilder) add(idx int, r *Rule) {
	cr := compileRule(r)
	if cr.flags == 0 {
		if cr.weight <= 0 {
			return
		}
		b.baseWeights = append(b.baseWeights, cr.weight)
		b.ruleIdx = append(b.ruleIdx, int32(idx))
		b.staticSum += cr.weight
		return
	}
	if cr.flags == ruleNightOnly {
		if cr.weight <= 0 {
			return
		}
		slot := int32(len(b.baseWeights))
		b.baseWeights = append(b.baseWeights, 0)
		b.ruleIdx = append(b.ruleIdx, int32(idx))
		b.flags |= ruleNightOnly
		b.nightDyn = append(b.nightDyn, nightRule{
			weight: cr.weight,
			slot:   slot,
		})
		return
	}
	if cr.flags == ruleHasMeal {
		baseW := max(0, cr.weight)
		activeW := max(0, cr.weight+cr.mealBoost)
		if baseW == 0 && activeW == 0 {
			return
		}
		slot := int32(len(b.baseWeights))
		b.baseWeights = append(b.baseWeights, baseW)
		b.ruleIdx = append(b.ruleIdx, int32(idx))
		b.staticSum += baseW
		if activeW != baseW {
			b.flags |= ruleHasMeal
			b.mealDyn = append(b.mealDyn, mealRule{
				activeW:  activeW,
				delta:    activeW - baseW,
				slot:     slot,
				mealMask: cr.mealMask,
			})
		}
		return
	}
	if cr.flags == ruleHasWork {
		baseW := max(0, cr.weight)
		activeW := max(0, cr.workWeight)
		if baseW == 0 && activeW == 0 {
			return
		}
		slot := int32(len(b.baseWeights))
		b.baseWeights = append(b.baseWeights, baseW)
		b.ruleIdx = append(b.ruleIdx, int32(idx))
		b.staticSum += baseW
		if activeW != baseW {
			b.flags |= ruleHasWork
			b.workDyn = append(b.workDyn, workRule{
				activeW:  activeW,
				delta:    activeW - baseW,
				slot:     slot,
				workMask: cr.workMask,
			})
		}
		return
	}
	slot := int32(len(b.baseWeights))
	b.baseWeights = append(b.baseWeights, 0)
	b.ruleIdx = append(b.ruleIdx, int32(idx))
	cr.slot = slot
	b.flags |= cr.flags
	b.dyn = append(b.dyn, cr)
}

func (b *poolBuilder) build() compiledPool {
	return compiledPool{
		baseWeights: b.baseWeights,
		ruleIdx:     b.ruleIdx,
		nightDyn:    b.nightDyn,
		mealDyn:     b.mealDyn,
		workDyn:     b.workDyn,
		dyn:         b.dyn,
		staticSum:   b.staticSum,
		poolFlags:   b.flags,
	}
}

// NewPolicy reads a pet's animations.json.
func NewPolicy(data []byte) (*Policy, error) {
	var rules []Rule
	if n := bytes.Count(data, []byte{'{'}); n > 0 {
		rules = make([]Rule, 0, min(n, max(len(data)/16, 1)))
	}
	if err := json.Unmarshal(data, &rules); err != nil {
		return nil, fmt.Errorf("animations.json: %w", err)
	}
	p := &Policy{
		Rules:    rules,
		byID:     make(map[string]Rule, len(rules)),
		indexed:  true,
		compiled: true,
	}
	var nIdle, nEvent, nClick int
	for i := range rules {
		switch rules[i].Pool {
		case "Idle":
			nIdle++
		case "Event":
			nEvent++
		case "Click":
			nClick++
		}
	}
	var (
		idleB, eventB, clickB poolBuilder
		otherB                map[string]*poolBuilder
	)
	if total := nIdle + nEvent + nClick; total > 0 {
		allW := make([]float64, total)
		allIdx := make([]int32, total)
		off := 0
		if nIdle > 0 {
			idleB.initBuf(allW[off:off:off+nIdle], allIdx[off:off:off+nIdle])
			off += nIdle
		}
		if nEvent > 0 {
			eventB.initBuf(allW[off:off:off+nEvent], allIdx[off:off:off+nEvent])
			off += nEvent
		}
		if nClick > 0 {
			clickB.initBuf(allW[off:off:off+nClick], allIdx[off:off:off+nClick])
		}
	}
	for i := range rules {
		r := &rules[i]
		if _, dup := p.byID[r.ID]; dup {
			return nil, fmt.Errorf("animations.json: %q twice", r.ID)
		}
		if err := r.checkSheet(); err != nil {
			return nil, err
		}
		p.byID[r.ID] = *r
		if r.sheet() {
			p.hasSheet = true
		} else {
			p.hasVideo = true
		}
		if r.Pool == "Disabled" {
			continue
		}
		switch r.Pool {
		case "Idle":
			idleB.add(i, r)
		case "Event":
			eventB.add(i, r)
		case "Click":
			clickB.add(i, r)
		default:
			if otherB == nil {
				otherB = make(map[string]*poolBuilder, 4)
			}
			b := otherB[r.Pool]
			if b == nil {
				b = &poolBuilder{}
				otherB[r.Pool] = b
			}
			b.add(i, r)
		}
	}
	p.idlePool = idleB.build()
	p.eventPool = eventB.build()
	p.clickPool = clickB.build()
	if len(otherB) > 0 {
		p.otherPools = make(map[string]*compiledPool, len(otherB))
		for k, b := range otherB {
			cp := b.build()
			p.otherPools[k] = &cp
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

func seasonIDOf(m time.Month) uint8 {
	switch {
	case m >= 3 && m <= 5:
		return seasonSpring
	case m >= 6 && m <= 8:
		return seasonSummer
	case m >= 9 && m <= 11:
		return seasonAutumn
	}
	return seasonWinter
}

// Meal hours, Big Blue Fish's defaults.
const (
	breakfastHour = 8
	lunchHour     = 12
	dinnerHour    = 18
)

var monthStart = [13]int{0, 0, 31, 59, 90, 120, 151, 181, 212, 243, 273, 304, 334}

func leapBit(y int) int {
	if y%4 == 0 && (y%100 != 0 || y%400 == 0) {
		return 1
	}
	return 0
}

func dayOfYear(m time.Month, d, leap int) int {
	doy := monthStart[m] + d - 1
	if m > time.February {
		doy += leap
	}
	return doy
}

func festivalDistanceFast(doy, leap int, kind uint8) float64 {
	switch kind {
	case festChristmas:
		t := 358 + leap
		if doy >= t {
			return float64(doy - t)
		}
		return float64(min(t-doy, doy+7))
	case festHalloween:
		t := 303 + leap
		if doy >= t {
			return float64(doy - t)
		}
		return float64(min(t-doy, doy+62))
	case festValentineOrMay20:
		var dFeb int
		if doy <= 44 {
			dFeb = 44 - doy
		} else {
			dFeb = min(doy-44, 365+leap-doy+44)
		}
		tMay := 139 + leap
		dMay := doy - tMay
		if dMay < 0 {
			dMay = -dMay
		}
		return float64(min(dFeb, dMay))
	default:
		return math.Inf(1)
	}
}

func festivalDistanceByDate(year int, month time.Month, day int, festival string) float64 {
	var kind uint8
	switch festival {
	case "Christmas":
		kind = festChristmas
	case "Halloween":
		kind = festHalloween
	case "ValentineOrMay20":
		kind = festValentineOrMay20
	default:
		return math.Inf(1)
	}
	leap := leapBit(year)
	return festivalDistanceFast(dayOfYear(month, day, leap), leap, kind)
}

// evalContext holds the decomposed calendar and clock values of a Context so
// Choose computes only the fields its pool needs, once across all rules.
type evalContext struct {
	year        int
	hour, min   int
	doy         int
	leap        int
	season      string
	minuteOfDay float64
	todayDays   int64
	festDist    [4]float64
	hourParity  int16
	seasonID    uint8
	mealMask    uint8
	workMask    uint8
	festMask    uint8
	isDay       bool
	isMorning   bool
	moveBad     bool
	coding      bool
	working     bool
}

func mealMaskOfSec(secOfDay int) uint8 {
	var m uint8
	if secOfDay >= (breakfastHour-1)*3600 && secOfDay <= (breakfastHour+1)*3600 {
		m |= mealBreakfast
	}
	if secOfDay >= (lunchHour-1)*3600 && secOfDay <= (lunchHour+1)*3600 {
		m |= mealLunch
	}
	if secOfDay >= (dinnerHour-1)*3600 && secOfDay <= (dinnerHour+1)*3600 {
		m |= mealDinner
	}
	return m
}

func newEvalContext(c Context) evalContext {
	t := c.Now
	y, m, d := t.Date()
	hour, minVal, sec := t.Clock()
	secOfDay := hour*3600 + minVal*60 + sec
	var wm uint8
	if c.Working {
		wm |= workWorking
	}
	if c.Coding {
		wm |= workCoding
	}
	leap := leapBit(y)
	return evalContext{
		year:        y,
		hour:        hour,
		min:         minVal,
		doy:         dayOfYear(m, d, leap),
		leap:        leap,
		season:      seasonOf(m),
		seasonID:    seasonIDOf(m),
		mealMask:    mealMaskOfSec(secOfDay),
		workMask:    wm,
		minuteOfDay: float64(secOfDay) / 60,
		todayDays:   daysFromCivil(y, int(m), d),
		hourParity:  int16(hour & 1),
		isDay:       hour >= 8 && hour < 23,
		isMorning:   hour >= 8 && hour < 11,
		moveBad:     minVal < 5 || minVal >= 55,
		coding:      c.Coding,
		working:     c.Working,
	}
}

// poolEvalContext is a compact, pointer-free evaluation context for compiled
// pools so Choose avoids allocating or zeroing string fields.
type poolEvalContext struct {
	festDist   [4]float64
	doy        int16
	hourParity int16
	leap       int8
	seasonID   uint8
	mealMask   uint8
	workMask   uint8
	festMask   uint8
	isDay      bool
	isMorning  bool
	moveBad    bool
}

func newPoolEvalContext(c Context, flags uint16) poolEvalContext {
	var wm uint8
	if c.Working {
		wm |= workWorking
	}
	if c.Coding {
		wm |= workCoding
	}
	ec := poolEvalContext{workMask: wm}
	t := c.Now
	if flags&needDateMask != 0 {
		y, m, d := t.Date()
		ec.seasonID = seasonIDOf(m)
		if flags&ruleHasFestival != 0 {
			leap := leapBit(y)
			ec.leap = int8(leap)
			ec.doy = int16(dayOfYear(m, d, leap))
		}
	}
	if flags&needClockMask != 0 {
		if flags&(ruleHasMove|ruleHasMeal) == 0 {
			hour := t.Hour()
			ec.isDay = hour >= 8 && hour < 23
			ec.isMorning = hour >= 8 && hour < 11
		} else {
			hour, minVal, sec := t.Clock()
			ec.isDay = hour >= 8 && hour < 23
			ec.isMorning = hour >= 8 && hour < 11
			ec.moveBad = minVal < 5 || minVal >= 55
			ec.hourParity = int16(hour & 1)
			if flags&ruleHasMeal != 0 {
				ec.mealMask = mealMaskOfSec(hour*3600 + minVal*60 + sec)
			}
		}
	}
	return ec
}

func atMealSec(meal string, secOfDay int) bool {
	switch meal {
	case "Breakfast":
		return secOfDay >= (breakfastHour-1)*3600 && secOfDay <= (breakfastHour+1)*3600
	case "Lunch":
		return secOfDay >= (lunchHour-1)*3600 && secOfDay <= (lunchHour+1)*3600
	case "Dinner":
		return secOfDay >= (dinnerHour-1)*3600 && secOfDay <= (dinnerHour+1)*3600
	case "Any":
		return mealMaskOfSec(secOfDay) != 0
	}
	return false
}

func (ec *poolEvalContext) festivalDistance(kind uint8) float64 {
	bit := uint8(1) << kind
	if ec.festMask&bit != 0 {
		return ec.festDist[kind]
	}
	d := festivalDistanceFast(int(ec.doy), int(ec.leap), kind)
	if !math.IsInf(d, 1) {
		ec.festMask |= bit
		ec.festDist[kind] = d
	}
	return d
}

// Weight is how likely r is against the other clips of its pool at c, 0 when it may not play.
func (p *Policy) Weight(r Rule, c Context) float64 {
	if r.Pool == "Disabled" {
		return 0
	}
	var (
		hasClock, hasDate bool
		hour, minVal, sec int
		year              int
		month             time.Month
		day               int
		season            string
	)
	if r.NightOnly || r.MoveKind != "" || r.MorningWeight != nil {
		if r.MoveKind != "" {
			hour, minVal, sec = c.Now.Clock()
			hasClock = true
			if minVal < 5 || minVal >= 55 || hour%2 != r.HourParity {
				return 0
			}
		} else {
			hour = c.Now.Hour()
		}
		if r.NightOnly && hour >= 8 && hour < 23 {
			return 0
		}
	}
	if r.SeasonOnly != "" || r.SummerWeight != nil || r.WinterWeight != nil {
		year, month, day = c.Now.Date()
		hasDate = true
		season = seasonOf(month)
		if r.SeasonOnly != "" && r.SeasonOnly != season {
			return 0
		}
	}
	w := r.Weight
	if r.SummerWeight != nil && season == "Summer" {
		w = *r.SummerWeight
	}
	if r.WinterWeight != nil && season == "Winter" {
		w = *r.WinterWeight
	}
	if r.MorningWeight != nil && hour >= 8 && hour < 11 {
		w = *r.MorningWeight
	}
	mealEligible := true
	if r.Festival != "" {
		if !hasDate {
			year, month, day = c.Now.Date()
		}
		d := festivalDistanceByDate(year, month, day, r.Festival)
		if r.FestivalMode == "Triangle" {
			w += (r.FestivalWeight - w) * max(0, 1-d/r.RadiusDays)
		} else {
			mealEligible = d <= r.RadiusDays
			if mealEligible {
				w = r.FestivalWeight
			}
		}
	}
	if mealEligible && r.Meal != "" {
		if !hasClock {
			hour, minVal, sec = c.Now.Clock()
		}
		if atMealSec(r.Meal, hour*3600+minVal*60+sec) {
			w += r.MealBoost
		}
	}
	if r.WorkKind == "Working" && c.Working || r.WorkKind == "Coding" && c.Coding {
		w = r.WorkWeight
	}
	return max(0, w)
}

func weightCompiled(cr *compiledRule, ec *poolEvalContext) float64 {
	f := cr.flags
	if f&ruleNightOnly != 0 && ec.isDay {
		return 0
	}
	if f&ruleSeasonOnly != 0 && cr.seasonOnly != ec.seasonID {
		return 0
	}
	if f&ruleHasMove != 0 && (ec.moveBad || ec.hourParity != cr.hourParity) {
		return 0
	}
	w := cr.weight
	if f&ruleHasSummer != 0 && ec.seasonID == seasonSummer {
		w = cr.summerWeight
	}
	if f&ruleHasWinter != 0 && ec.seasonID == seasonWinter {
		w = cr.winterWeight
	}
	if f&ruleHasMorning != 0 && ec.isMorning {
		w = cr.morningWeight
	}
	mealEligible := true
	if f&ruleHasFestival != 0 {
		if cr.festKind == festUnknown {
			if f&ruleFestTriangle != 0 {
				if cr.radiusDays < 0 {
					w += (cr.festivalWeight - w) * max(0, 1-math.Inf(1)/cr.radiusDays)
				}
			} else {
				mealEligible = false
			}
		} else {
			d := ec.festivalDistance(cr.festKind)
			if f&ruleFestTriangle != 0 {
				w += (cr.festivalWeight - w) * max(0, 1-d/cr.radiusDays)
			} else {
				mealEligible = d <= cr.radiusDays
				if mealEligible {
					w = cr.festivalWeight
				}
			}
		}
	}
	if f&ruleHasMeal != 0 && mealEligible && ec.mealMask&cr.mealMask != 0 {
		w += cr.mealBoost
	}
	if f&ruleHasWork != 0 && ec.workMask&cr.workMask != 0 {
		w = cr.workWeight
	}
	return max(0, w)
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
	if mealEligible && r.Meal != "" && atMealSec(r.Meal, int(math.Round(ec.minuteOfDay*60))) {
		w += r.MealBoost
	}
	if r.WorkKind == "Working" && ec.working || r.WorkKind == "Coding" && ec.coding {
		w = r.WorkWeight
	}
	return max(0, w)
}

func (p *Policy) compiledPoolFor(pool string) *compiledPool {
	switch pool {
	case "Event":
		if len(p.eventPool.baseWeights) > 0 {
			return &p.eventPool
		}
		return nil
	case "Idle":
		if len(p.idlePool.baseWeights) > 0 {
			return &p.idlePool
		}
		return nil
	case "Click":
		if len(p.clickPool.baseWeights) > 0 {
			return &p.clickPool
		}
		return nil
	case "Disabled":
		return nil
	default:
		if p.otherPools == nil {
			return nil
		}
		cp := p.otherPools[pool]
		if cp == nil || len(cp.baseWeights) == 0 {
			return nil
		}
		return cp
	}
}

// Choose picks a clip of pool by weight; ok is false when none may play.
func (p *Policy) Choose(pool string, c Context, rnd *rand.Rand) (r Rule, ok bool) {
	if !p.compiled {
		idx, found := p.chooseSlowIdx(pool, c, rnd)
		if !found {
			return Rule{}, false
		}
		return p.Rules[idx], true
	}
	cp := p.compiledPoolFor(pool)
	if cp == nil {
		return Rule{}, false
	}
	if cp.poolFlags == 0 {
		if cp.staticSum <= 0 {
			return Rule{}, false
		}
		point := rnd.Float64() * cp.staticSum
		ws := cp.baseWeights
		for i, w := range ws {
			if point -= w; point < 0 {
				return p.Rules[cp.ruleIdx[i]], true
			}
		}
		return p.Rules[cp.ruleIdx[len(ws)-1]], true
	}
	if cp.poolFlags == ruleNightOnly {
		if hour := c.Now.Hour(); hour >= 8 && hour < 23 {
			if cp.staticSum <= 0 {
				return Rule{}, false
			}
			point := rnd.Float64() * cp.staticSum
			ws := cp.baseWeights
			for i, w := range ws {
				if point -= w; point < 0 {
					return p.Rules[cp.ruleIdx[i]], true
				}
			}
			for i := len(ws) - 1; i >= 0; i-- {
				if ws[i] > 0 {
					return p.Rules[cp.ruleIdx[i]], true
				}
			}
			return Rule{}, false
		}
	}
	var idx int32
	if len(cp.baseWeights) <= 8 {
		idx, ok = p.chooseDynamicSmallIdx(cp, c, rnd)
	} else {
		idx, ok = p.chooseDynamicIdx(cp, c, rnd)
	}
	if !ok {
		return Rule{}, false
	}
	return p.Rules[idx], true
}

func (p *Policy) evalDynamicWeights(cp *compiledPool, ws []float64, ec *poolEvalContext) float64 {
	sum := cp.staticSum
	if !ec.isDay && len(cp.nightDyn) > 0 {
		for i := range cp.nightDyn {
			nr := &cp.nightDyn[i]
			ws[nr.slot] = nr.weight
			sum += nr.weight
		}
	}
	if ec.mealMask != 0 && len(cp.mealDyn) > 0 {
		for i := range cp.mealDyn {
			mr := &cp.mealDyn[i]
			if ec.mealMask&mr.mealMask != 0 {
				ws[mr.slot] = mr.activeW
				sum += mr.delta
			}
		}
	}
	if ec.workMask != 0 && len(cp.workDyn) > 0 {
		for i := range cp.workDyn {
			wr := &cp.workDyn[i]
			if ec.workMask&wr.workMask != 0 {
				ws[wr.slot] = wr.activeW
				sum += wr.delta
			}
		}
	}
	for i := range cp.dyn {
		d := &cp.dyn[i]
		if w := weightCompiled(d, ec); w > 0 {
			ws[d.slot] = w
			sum += w
		}
	}
	return sum
}

func (p *Policy) sampleWeightsIdx(cp *compiledPool, ws []float64, sum float64, rnd *rand.Rand) (int32, bool) {
	if sum <= 0 {
		return 0, false
	}
	point := rnd.Float64() * sum
	i := 0
	for ; i+4 <= len(ws); i += 4 {
		s4 := (ws[i] + ws[i+1]) + (ws[i+2] + ws[i+3])
		if point < s4 {
			break
		}
		point -= s4
	}
	for ; i < len(ws); i++ {
		if point -= ws[i]; point < 0 {
			return cp.ruleIdx[i], true
		}
	}
	for i := len(ws) - 1; i >= 0; i-- {
		if ws[i] > 0 {
			return cp.ruleIdx[i], true
		}
	}
	return 0, false
}

func (p *Policy) chooseDynamicSmallIdx(cp *compiledPool, c Context, rnd *rand.Rand) (int32, bool) {
	ec := newPoolEvalContext(c, cp.poolFlags)
	var wbuf [8]float64
	ws := wbuf[:len(cp.baseWeights)]
	copy(ws, cp.baseWeights)
	sum := p.evalDynamicWeights(cp, ws, &ec)
	return p.sampleWeightsIdx(cp, ws, sum, rnd)
}

func (p *Policy) chooseDynamicIdx(cp *compiledPool, c Context, rnd *rand.Rand) (int32, bool) {
	ec := newPoolEvalContext(c, cp.poolFlags)
	n := len(cp.baseWeights)
	var wbuf [128]float64
	var ws []float64
	if n <= len(wbuf) {
		ws = wbuf[:n]
	} else {
		ws = make([]float64, n)
	}
	copy(ws, cp.baseWeights)
	sum := p.evalDynamicWeights(cp, ws, &ec)
	return p.sampleWeightsIdx(cp, ws, sum, rnd)
}

func (p *Policy) chooseSlowIdx(pool string, c Context, rnd *rand.Rand) (int32, bool) {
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
			return 0, false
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
		return 0, false
	}
	point := rnd.Float64() * sum
	for _, e := range all {
		if point -= e.w; point < 0 {
			return int32(e.idx), true
		}
	}
	return int32(all[len(all)-1].idx), true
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

// nearestMonthDay returns the minimum distance in days from todayDays (in year)
// to (y, m, d) across year-1, year, and year+1.
func nearestMonthDay(todayDays int64, year, m, d int) int64 {
	diff := todayDays - daysFromCivil(year, m, d)
	if diff >= 0 {
		if diff <= 182 {
			return diff
		}
		next := daysFromCivil(year+1, m, d) - todayDays
		if next < 0 {
			next = -next
		}
		return min(diff, next)
	}
	absDiff := -diff
	if absDiff <= 182 {
		return absDiff
	}
	prev := todayDays - daysFromCivil(year-1, m, d)
	if prev < 0 {
		prev = -prev
	}
	return min(absDiff, prev)
}

// festivalDistanceDays is how many days todayDays (in year) is from the nearest
// day of festival, from last year's to next year's. The lunar festivals (Spring
// Festival, Lantern, Dragon Boat, Qixi, Mid-Autumn, Laba) need a Chinese
// lunisolar calendar this port does not have yet, so they are infinitely far
// and their clips keep their plain weight.
func festivalDistanceDays(todayDays int64, year int, festival string) float64 {
	switch festival {
	case "Christmas":
		return float64(nearestMonthDay(todayDays, year, int(time.December), 25))
	case "Halloween":
		return float64(nearestMonthDay(todayDays, year, int(time.October), 31))
	case "ValentineOrMay20":
		return float64(min(
			nearestMonthDay(todayDays, year, int(time.February), 14),
			nearestMonthDay(todayDays, year, int(time.May), 20),
		))
	default:
		return math.Inf(1)
	}
}
