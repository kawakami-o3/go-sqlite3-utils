package vdbe

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/kawakami-o3/go-sqlite3-utils/internal/fp"
	"github.com/kawakami-o3/go-sqlite3-utils/internal/record"
)

// This file is date.c: the date and time functions.

const (
	dayMs = 86400000
	// unixEpochMs is 1970-01-01 as a julian day number in milliseconds.
	unixEpochMs = 210866760000000
	// maxJD is 9999-12-31 23:59:59.999.
	maxJD = 464269060799999
)

// dateTime is sqlite3's DateTime. Which of its parts are valid decides what
// the modifiers do, so each step here leaves them as sqlite3 does.
type dateTime struct {
	jd                          int64 // iJD: the julian day number times 86400000
	year, month, day            int
	hour, minute                int
	tz                          int // the offset of the time zone in minutes
	sec                         float64
	validJD, validYMD, validHMS bool
	floor                       int  // nFloor: days to go back for "floor"
	raw                         bool // rawS: sec is a number without a meaning yet
	isError                     bool
	subsec                      bool
	isUTC, isLocal              bool
}

// dateContext is the call of a date function.
type dateContext struct {
	vm   *VM
	name string
	err  error
}

// notPure is sqlite3NotPureFunc: whether the call may depend on the time and
// the time zone. In an index it is an error.
func (c *dateContext) notPure() bool {
	if c.vm.prog.Ops[c.vm.pc-1].Opcode != OpPureFunc {
		return true
	}
	c.err = fmt.Errorf("non-deterministic use of %s() in an index", c.name)
	return false
}

// digits is getDigits: numbers of a fixed length, each described by its length,
// its least and its greatest value, and the character after it, or 0 for any.
type digits struct {
	n, min, max int
	next        byte
}

var (
	clockDigits  = []digits{{2, 0, 24, ':'}, {2, 0, 59, 0}}
	zoneDigits   = []digits{{2, 0, 14, ':'}, {2, 0, 59, 0}}
	secondDigits = []digits{{2, 0, 59, 0}}
	dateDigits   = []digits{{4, 0, 14712, '-'}, {2, 1, 12, '-'}, {2, 1, 31, 0}}
)

// readDigits returns the numbers at the start of z, as many as it can read.
func readDigits(z cstr, format []digits) []int {
	var out []int
	i := 0
	for _, f := range format {
		v := 0
		for range f.n {
			if !isDigit(z.at(i)) {
				return out
			}
			v = v*10 + int(z.at(i)-'0')
			i++
		}
		if v < f.min || v > f.max || f.next != 0 && f.next != z.at(i) {
			return out
		}
		out = append(out, v)
		i++
	}
	return out
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

func (z cstr) skipSpace() cstr {
	for isSpace(z.at(0)) {
		z = z[1:]
	}
	return z
}

// parseZone is parseTimezone: "+HH:MM", "-HH:MM", "Z" or nothing.
func (d *dateTime) parseZone(z cstr) bool {
	z = z.skipSpace()
	d.tz = 0
	sign := 1
	switch z.at(0) {
	case '-':
		sign = -1
	case '+':
	case 'Z', 'z':
		d.isLocal, d.isUTC = false, true
		return len(z[1:].skipSpace()) == 0
	default:
		return len(z) == 0
	}
	v := readDigits(z[1:], zoneDigits)
	if len(v) != 2 {
		return false
	}
	d.tz = sign * (v[1] + v[0]*60)
	if d.tz == 0 {
		d.isLocal, d.isUTC = false, true
	}
	return len(z[6:].skipSpace()) == 0
}

// parseClock is parseHhMmSs: HH:MM, HH:MM:SS or HH:MM:SS.FFF and a time zone.
func (d *dateTime) parseClock(z cstr) bool {
	v := readDigits(z, clockDigits)
	if len(v) != 2 {
		return false
	}
	z = z[5:]
	s, ms := 0, 0.0
	if z.at(0) == ':' {
		z = z[1:]
		sv := readDigits(z, secondDigits)
		if len(sv) != 1 {
			return false
		}
		s, z = sv[0], z[2:]
		if z.at(0) == '.' && isDigit(z.at(1)) {
			scale := 1.0
			for z = z[1:]; isDigit(z.at(0)); z = z[1:] {
				ms = ms*10 + float64(z[0]) - '0'
				scale *= 10
			}
			// Not rounded up to the next second.
			if ms /= scale; ms > 0.999 {
				ms = 0.999
			}
		}
	}
	if v[0] == 24 && (v[1] != 0 || s != 0 || ms != 0) {
		return false
	}
	d.validJD, d.raw, d.validHMS = false, false, true
	d.hour, d.minute, d.sec = v[0], v[1], float64(s)+ms
	return d.parseZone(z)
}

func (d *dateTime) fail() { *d = dateTime{isError: true} }

// computeJD makes jd valid, from the date and the time.
func (d *dateTime) computeJD() {
	if d.validJD {
		return
	}
	y, m, day := 2000, 1, 1
	if d.validYMD {
		y, m, day = d.year, d.month, d.day
	} else if d.validHMS && d.hour == 24 {
		d.hour, day = 0, 2
	}
	if y < -4713 || y > 9999 || d.raw {
		d.fail()
		return
	}
	if m <= 2 {
		y--
		m += 12
	}
	a := (y + 4800) / 100
	b := 38 - a + a/4
	x1 := 36525 * (y + 4716) / 100
	x2 := 306001 * (m + 1) / 10000
	d.jd = int64((float64(x1+x2+day+b) - 1524.5) * dayMs)
	d.validJD = true
	if d.validHMS {
		d.jd += int64(d.hour*3600000+d.minute*60000) + int64(d.sec*1000+0.5)
		if d.tz != 0 {
			d.jd -= int64(d.tz * 60000)
			d.clear()
			d.isUTC, d.isLocal = true, false
		}
	}
}

func daysOfMonth(y, m int) int {
	switch {
	case 1<<m&0x15aa != 0:
		return 31
	case m != 2:
		return 30
	case y%4 == 0 && (y%100 != 0 || y%400 == 0):
		return 29
	}
	return 28
}

// computeFloor sets floor to the days of the date past the end of its month.
func (d *dateTime) computeFloor() { d.floor = max(d.day-daysOfMonth(d.year, d.month), 0) }

// parseDate is parseYyyyMmDd: YYYY-MM-DD and maybe a time.
func (d *dateTime) parseDate(z cstr) bool {
	neg := z.at(0) == '-'
	if neg {
		z = z[1:]
	}
	v := readDigits(z, dateDigits)
	if len(v) != 3 {
		return false
	}
	y, m, day := v[0], v[1], v[2]
	z = z[10:]
	for isSpace(z.at(0)) || z.at(0) == 'T' {
		z = z[1:]
	}
	if d.parseClock(z) {
		if d.hour == 24 {
			d.hour = 0
			day++
			if n := daysOfMonth(y, m); day > n {
				day -= n
				if m++; m > 12 {
					m = 1
					y++
				}
			}
		}
	} else if len(z) == 0 {
		d.validHMS = false
	} else {
		return false
	}
	d.validJD, d.validYMD = false, true
	if neg {
		y = -y
	}
	d.year, d.month, d.day = y, m, day
	d.computeFloor()
	if d.tz != 0 {
		d.computeJD()
	}
	return true
}

// setNow is setDateTimeToCurrent.
func (d *dateTime) setNow(c *dateContext) bool {
	if c.vm.now == 0 {
		c.vm.now = time.Now().UnixMilli() + unixEpochMs
	}
	d.jd = c.vm.now
	if d.jd <= 0 {
		return false
	}
	d.validJD, d.isUTC, d.isLocal = true, true, false
	d.clear()
	return true
}

// setRaw is setRawDateNumber: r is a julian day number or the seconds since
// 1970, which the modifiers tell.
func (d *dateTime) setRaw(r float64) {
	d.sec, d.raw = r, true
	if r >= 0 && r < 5373484.5 {
		d.jd = int64(r*dayMs + 0.5)
		d.validJD = true
	}
}

// parse is parseDateOrTime.
func (d *dateTime) parse(c *dateContext, z cstr) bool {
	if d.parseDate(z) || d.parseClock(z) {
		return true
	}
	if equalFold(string(z), "now") && c.notPure() {
		return d.setNow(c)
	}
	if r, _, ok := fp.AtoF(z); ok {
		d.setRaw(r)
		return true
	}
	if (equalFold(string(z), "subsec") || equalFold(string(z), "subsecond")) && c.notPure() {
		d.subsec = true
		return d.setNow(c)
	}
	return false
}

func validJD(jd int64) bool { return jd >= 0 && jd <= maxJD }

func (d *dateTime) computeYMD() {
	if d.validYMD {
		return
	}
	if !d.validJD {
		d.year, d.month, d.day = 2000, 1, 1
	} else if !validJD(d.jd) {
		d.fail()
		return
	} else {
		z := int((d.jd + dayMs/2) / dayMs)
		alpha := int((float64(z)+32044.75)/36524.25) - 52
		a := z + 1 + alpha - (alpha+100)/4 + 25
		b := a + 1524
		c := int((float64(b) - 122.1) / 365.25)
		dd := 36525 * (c & 32767) / 100
		e := int(float64(b-dd) / 30.6001)
		d.day = b - dd - int(30.6001*float64(e))
		d.month = e - 13
		if e < 14 {
			d.month = e - 1
		}
		d.year = c - 4715
		if d.month > 2 {
			d.year = c - 4716
		}
	}
	d.validYMD = true
}

func (d *dateTime) computeHMS() {
	if d.validHMS {
		return
	}
	d.computeJD()
	ms := int((d.jd + dayMs/2) % dayMs)
	d.sec = float64(ms%60000) / 1000
	d.minute, d.hour = ms/60000%60, ms/3600000
	d.raw, d.validHMS = false, true
}

func (d *dateTime) computeAll() {
	d.computeYMD()
	d.computeHMS()
}

// clear is clearYMD_HMS_TZ.
func (d *dateTime) clear() { d.validYMD, d.validHMS, d.tz = false, false, 0 }

// toLocal is toLocaltime. The rules of the time zone are those of 2000 to 2003
// for a year that is not from 1970 to 2037.
func (d *dateTime) toLocal(c *dateContext) bool {
	// Go falls back to UTC for a zone it cannot read, such as the rules
	// "EST5EDT4,M3.2.0,M11.1.0" that localtime_r() knows.
	if tz := strings.TrimPrefix(os.Getenv("TZ"), ":"); tz != "" && tz != "UTC" && time.Local.String() == "UTC" {
		c.err = fmt.Errorf("unsupported: the time zone %q", tz)
		return false
	}
	d.computeJD()
	x, diff := *d, 0
	if d.jd < 210866760000000 || d.jd > 213014145600000 {
		x.computeAll()
		diff = 2000 + x.year%4 - x.year
		x.year += diff
		x.validJD = false
		x.computeJD()
	}
	t := time.Unix(x.jd/1000-unixEpochMs/1000, 0).Local()
	d.year, d.month, d.day = t.Year()-diff, int(t.Month()), t.Day()
	d.hour, d.minute = t.Hour(), t.Minute()
	d.sec = float64(t.Second()) + float64(d.jd%1000)*0.001
	d.validYMD, d.validHMS, d.validJD = true, true, false
	d.raw, d.tz, d.isError = false, 0, false
	return true
}

// toUTC is the modifier "utc".
func (d *dateTime) toUTC(c *dateContext) bool {
	if d.isUTC {
		return true
	}
	d.computeJD()
	guess, diff := d.jd, int64(0)
	for range 4 {
		guess -= diff
		n := dateTime{jd: guess, validJD: true}
		if !n.toLocal(c) {
			return false
		}
		n.computeJD()
		if diff = n.jd - d.jd; diff == 0 {
			break
		}
	}
	*d = dateTime{jd: guess, validJD: true, isUTC: true}
	return true
}

// autoAdjust is autoAdjustDate, the modifier "auto".
func (d *dateTime) autoAdjust() {
	if !d.raw || d.validJD {
		d.raw = false
	} else if d.sec >= -210866760000 && d.sec <= 253402300799 {
		d.setUnix(d.sec*1000 + unixEpochMs)
	}
}

func (d *dateTime) setUnix(r float64) {
	d.clear()
	d.jd = int64(r + 0.5)
	d.validJD, d.raw = true, false
}

// setDay begins "start of" and "end of": the time of day becomes h:m:s.
func (d *dateTime) setDay(h, m int, s float64) bool {
	if !d.validJD && !d.validYMD && !d.validHMS {
		return false
	}
	d.computeYMD()
	d.hour, d.minute, d.sec = h, m, s
	d.validHMS, d.raw, d.tz, d.validJD = true, false, 0, false
	return true
}

// addMonths brings the month back between 1 and 12 once n are added to it.
func (d *dateTime) addMonths(n int) {
	d.month += n
	x := (d.month - 12) / 12
	if d.month > 0 {
		x = (d.month - 1) / 12
	}
	d.year += x
	d.month -= x * 12
	d.computeFloor()
	d.validJD = false
}

// modify is parseModifier, for the modifier z that is argument idx. It returns
// false if there is no such modifier, or it is not allowed here.
func (d *dateTime) modify(c *dateContext, z cstr, idx int) bool {
	s := lowerText(z)
	switch s {
	case "auto":
		if idx > 1 {
			return false
		}
		d.autoAdjust()
		return true
	case "ceiling", "floor":
		d.computeJD()
		if s == "floor" {
			d.jd -= int64(d.floor) * dayMs
		} else {
			d.floor = 0
		}
		d.clear()
		return true
	case "julianday":
		if idx > 1 || !d.validJD || !d.raw {
			return false
		}
		d.raw = false
		return true
	case "localtime":
		if !c.notPure() {
			return false
		}
		if !d.isLocal && !d.toLocal(c) {
			return false
		}
		d.isUTC, d.isLocal = false, true
		return true
	case "unixepoch":
		r := d.sec*1000 + unixEpochMs
		if !d.raw || idx > 1 || r < 0 || r >= maxJD+1 {
			return false
		}
		d.setUnix(r)
		return true
	case "utc":
		return c.notPure() && d.toUTC(c)
	case "subsec", "subsecond":
		d.subsec = true
		return true
	}
	if unit, ok := strings.CutPrefix(s, "start of "); ok {
		if !d.setDay(0, 0, 0) {
			return false
		}
		switch unit {
		case "month":
			d.day = 1
		case "year":
			d.month, d.day = 1, 1
		case "day":
		default:
			return false
		}
		return true
	}
	if unit, ok := strings.CutPrefix(s, "end of "); ok {
		if !d.setDay(23, 59, 59.999) {
			return false
		}
		switch unit {
		case "month":
			d.day = 1
			if d.month++; d.month > 12 {
				d.year++
				d.month = 1
			}
			d.computeFloor()
			d.computeJD()
			d.jd -= int64(d.floor+1) * dayMs
			d.clear()
		case "year":
			d.month, d.day = 12, 31
		case "day":
		default:
			return false
		}
		return true
	}
	if n, ok := strings.CutPrefix(s, "weekday "); ok {
		return d.weekday(n)
	}
	if c := z.at(0); c == '+' || c == '-' || isDigit(c) {
		return d.add(z)
	}
	return false
}

// weekday is the modifier "weekday N": on to the next day N, or back to the
// last one with a minus sign.
func (d *dateTime) weekday(s string) bool {
	r, _, ok := fp.AtoF([]byte(s))
	if !ok || r < -6 || r > 6 || r != float64(int(r)) {
		return false
	}
	n := int64(max(r, -r))
	d.computeAll()
	d.tz, d.validJD = 0, false
	d.computeJD()
	if day := (d.jd + 129600000) / dayMs % 7; day != n {
		if day > n {
			day -= 7
		}
		d.jd += (n - day) * dayMs
		if strings.Contains(s, "-") {
			d.jd -= 7 * dayMs
		}
	}
	d.clear()
	return true
}

// dateUnits are the units of "NNN units". A float32 in sqlite3 holds limit.
var dateUnits = []struct {
	name    string
	limit   float32
	seconds float64
}{
	{"second", 4.6427e+14, 1}, {"minute", 7.7379e+12, 60}, {"hour", 1.2897e+11, 3600},
	{"day", 5373485, 86400}, {"month", 176546, 2592000}, {"year", 14713, 31536000},
}

// add is a modifier that begins with a number: "NNN days", "+HH:MM:SS",
// "+YYYY-MM-DD" or "+YYYY-MM-DD HH:MM".
func (d *dateTime) add(z cstr) bool {
	sign := z[0]
	n := 1
	for ; n < len(z) && z[n] != ':' && !isSpace(z[n]); n++ {
		if z[n] == '-' && (n == 5 || n == 6) && len(readDigits(z[1:], []digits{{n - 1, 0, 14712, 0}})) == 1 {
			break
		}
	}
	r, _, ok := fp.AtoF(z[:n])
	if !ok {
		return false
	}
	clock := z
	if z.at(n) == '-' {
		if sign != '+' && sign != '-' {
			return false
		}
		v := readDigits(z[1:], []digits{{n - 1, 0, 14712, '-'}, {2, 0, 12, '-'}, {2, 0, 31, 0}})
		if len(v) != 3 || v[1] >= 12 || v[2] >= 31 {
			return false
		}
		z = z[n-5:] // as if the year had four digits
		d.computeAll()
		if sign == '-' {
			v[0], v[1], v[2] = -v[0], -v[1], -v[2]
		}
		d.year += v[0]
		d.addMonths(v[1])
		d.computeJD()
		d.validHMS, d.validYMD = false, false
		d.jd += int64(v[2]) * dayMs
		if z.at(11) == 0 {
			return true
		}
		if !isSpace(z.at(11)) || len(readDigits(z[12:], clockDigits)) != 2 {
			return false
		}
		clock, n = z[12:], 2
	}
	if clock.at(n) == ':' {
		if !isDigit(clock[0]) {
			clock = clock[1:]
		}
		var t dateTime
		if !t.parseClock(clock) {
			return false
		}
		t.computeJD()
		ms := (t.jd - dayMs/2) % dayMs
		if sign == '-' {
			ms = -ms
		}
		d.computeJD()
		d.clear()
		d.jd += ms
		return true
	}
	unit := lowerText(z[n:].skipSpace())
	unit = strings.TrimSuffix(unit, "s")
	d.computeJD()
	d.floor = 0
	found := false
	for _, u := range dateUnits {
		if u.name != unit || r <= -float64(u.limit) || r >= float64(u.limit) {
			continue
		}
		round := 0.5
		if r < 0 {
			round = -0.5
		}
		switch unit {
		case "month":
			d.computeAll()
			d.addMonths(int(r))
			r -= float64(int(r))
		case "year":
			d.computeAll()
			d.year += int(r)
			d.addMonths(0)
			r -= float64(int(r))
		}
		d.computeJD()
		d.jd += int64(r*1000*u.seconds + round)
		found = true
	}
	d.clear()
	return found
}

// parseArgs is isDate: the time of a time value and its modifiers.
func (c *dateContext) parseArgs(args []record.Value) (d dateTime, ok bool) {
	if len(args) == 0 {
		return d, c.notPure() && d.setNow(c)
	}
	if isNumber(args[0]) {
		d.setRaw(RealValue(args[0]))
	} else if z, ok := cText(args[0]); !ok || !d.parse(c, z) {
		return d, false
	}
	for i, a := range args[1:] {
		if z, ok := cText(a); !ok || !d.modify(c, z, i+1) {
			return d, false
		}
	}
	d.computeJD()
	if d.isError || !validJD(d.jd) {
		return d, false
	}
	if len(args) == 1 && d.validYMD && d.day > 28 {
		d.validYMD = false // 2023-02-31 is 2023-03-03
	}
	return d, true
}

// cText is the text of v up to its first NUL, and whether v is not NULL.
func cText(v record.Value) (cstr, bool) {
	if v.IsNull() {
		return nil, false
	}
	b, _, _ := bytes.Cut(funcText(v), []byte{0})
	return b, true
}

// lowerText folds ASCII letters only, as sqlite3_stricmp does.
func lowerText(z cstr) string {
	out := bytes.Clone(z)
	for i := range out {
		out[i] = lower(out[i])
	}
	return string(out)
}

// dateFunc is the function called name, which shows a time by format.
func dateFunc(name string, format func(*dateTime) record.Value) func(*VM, []record.Value) (record.Value, error) {
	return func(vm *VM, args []record.Value) (record.Value, error) {
		c := &dateContext{vm: vm, name: name}
		d, ok := c.parseArgs(args)
		if c.err != nil || !ok {
			return null, c.err
		}
		return format(&d), nil
	}
}

func (d *dateTime) ymd() string {
	sign := ""
	if d.year < 0 {
		sign = "-"
	}
	return fmt.Sprintf("%s%04d-%02d-%02d", sign, max(d.year, -d.year), d.month, d.day)
}

func (d *dateTime) hms() string {
	if d.subsec {
		ms := int(1000*d.sec + 0.5)
		return fmt.Sprintf("%02d:%02d:%02d.%03d", d.hour, d.minute, ms/1000, ms%1000)
	}
	return fmt.Sprintf("%02d:%02d:%02d", d.hour, d.minute, int(d.sec))
}

func formatDate(d *dateTime) record.Value {
	d.computeYMD()
	return textVal([]byte(d.ymd()))
}

func formatTime(d *dateTime) record.Value {
	d.computeHMS()
	return textVal([]byte(d.hms()))
}

func formatDatetime(d *dateTime) record.Value {
	d.computeAll()
	return textVal([]byte(d.ymd() + " " + d.hms()))
}

func julianday(d *dateTime) record.Value { return realVal(float64(d.jd) / dayMs) }

func unixepoch(d *dateTime) record.Value {
	if d.subsec {
		return realVal(float64(d.jd-unixEpochMs) / 1000)
	}
	return intVal(d.jd/1000 - unixEpochMs/1000)
}

// yearDay is daysAfterJan01, and weekDay the days after the last Sunday.
func (d *dateTime) yearDay() int {
	jan := *d
	jan.validJD, jan.month, jan.day = false, 1, 1
	jan.computeJD()
	return int((d.jd - jan.jd + dayMs/2) / dayMs)
}

func (d *dateTime) weekDay() int { return int((d.jd + 129600000) / dayMs % 7) }

// thursday is the Thursday in the week of d, which begins on Monday.
func (d *dateTime) thursday() dateTime {
	y := *d
	y.jd += int64(3-(d.weekDay()+6)%7) * dayMs
	y.validYMD = false
	y.computeYMD()
	return y
}

// strftimeFunc is strftime(format, time value, modifiers...).
func strftimeFunc(vm *VM, args []record.Value) (record.Value, error) {
	if len(args) == 0 {
		return null, nil
	}
	format, ok := cText(args[0])
	if !ok {
		return null, nil
	}
	c := &dateContext{vm: vm, name: "strftime"}
	d, ok := c.parseArgs(args[1:])
	if c.err != nil || !ok {
		return null, c.err
	}
	d.computeAll()
	hour12 := (d.hour+11)%12 + 1
	out := []byte{}
	put := func(f string, a ...any) { out = fmt.Appendf(out, f, a...) }
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			out = append(out, format[i])
			continue
		}
		i++
		switch format.at(i) {
		case 'd':
			put("%02d", d.day)
		case 'e':
			put("%2d", d.day)
		case 'f':
			out = fp.Append(out, d.sec, fp.Spec{Verb: 'f', Precision: 3, Width: 6, Zero: true})
		case 'F':
			put("%04d-%02d-%02d", d.year, d.month, d.day)
		case 'G':
			y := d.thursday()
			put("%04d", y.year)
		case 'g':
			y := d.thursday()
			put("%02d", y.year%100)
		case 'H':
			put("%02d", d.hour)
		case 'k':
			put("%2d", d.hour)
		case 'I':
			put("%02d", hour12)
		case 'l':
			put("%2d", hour12)
		case 'j':
			put("%03d", d.yearDay()+1)
		case 'J':
			out = fp.Append(out, float64(d.jd)/dayMs, fp.Spec{Verb: 'g', Precision: 16})
		case 'm':
			put("%02d", d.month)
		case 'M':
			put("%02d", d.minute)
		case 'p':
			put("%s", []string{"AM", "PM"}[d.hour/12])
		case 'P':
			put("%s", []string{"am", "pm"}[d.hour/12])
		case 'R':
			put("%02d:%02d", d.hour, d.minute)
		case 's':
			if d.subsec {
				out = fp.Append(out, float64(d.jd-unixEpochMs)/1000, fp.Spec{Verb: 'f', Precision: 3})
			} else {
				put("%d", d.jd/1000-unixEpochMs/1000)
			}
		case 'S':
			put("%02d", int(d.sec))
		case 'T':
			put("%02d:%02d:%02d", d.hour, d.minute, int(d.sec))
		case 'u':
			put("%d", (d.weekDay()+6)%7+1)
		case 'w':
			put("%d", d.weekDay())
		case 'U':
			put("%02d", (d.yearDay()-d.weekDay()+7)/7)
		case 'V':
			y := d.thursday()
			put("%02d", y.yearDay()/7+1)
		case 'W':
			put("%02d", (d.yearDay()-(d.weekDay()+6)%7+7)/7)
		case 'Y':
			put("%04d", d.year)
		case '%':
			out = append(out, '%')
		default:
			return null, nil
		}
	}
	return textVal(out), nil
}

// timediffFunc is timediff(a, b): what to add to b to get a.
func timediffFunc(vm *VM, args []record.Value) (record.Value, error) {
	c := &dateContext{vm: vm, name: "timediff"}
	a, ok := c.parseArgs(args[:1])
	if c.err != nil || !ok {
		return null, c.err
	}
	b, ok := c.parseArgs(args[1:])
	if c.err != nil || !ok {
		return null, c.err
	}
	a.computeAll()
	b.computeAll()
	// The years and months between them, then the rest.
	sign, dir := '+', 1
	if a.jd < b.jd {
		sign, dir = '-', -1
	}
	years := dir * (a.year - b.year)
	months := dir * (a.month - b.month)
	move := func() {
		b.validJD = false
		b.computeJD()
	}
	if years != 0 {
		b.year = a.year
		move()
	}
	if months < 0 {
		years--
		months += 12
	}
	if months != 0 {
		b.month = a.month
		move()
	}
	for int64(dir)*(a.jd-b.jd) < 0 {
		if months--; months < 0 {
			months = 11
			years--
		}
		if b.month -= dir; b.month < 1 {
			b.month = 12
			b.year--
		} else if b.month > 12 {
			b.month = 1
			b.year++
		}
		move()
	}
	// The rest, as a time of January of the year 0.
	a.jd = int64(dir)*(a.jd-b.jd) + 148699540800000
	a.clear()
	a.computeAll()
	out := fmt.Appendf(nil, "%c%04d-%02d-%02d %02d:%02d:", sign, years, months, a.day-1, a.hour, a.minute)
	return textVal(fp.Append(out, a.sec, fp.Spec{Verb: 'f', Precision: 3, Width: 6, Zero: true})), nil
}
