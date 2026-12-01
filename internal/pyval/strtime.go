package pyval

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	weekdayNames = []string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}
	monthNames   = []string{"", "January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
)

func pyWeekday(t time.Time) int { return int(t.Weekday()+6) % 7 }

// Strftime formats dt with C/glibc strftime semantics in the C locale, as
// CPython does on Linux, including glibc's flag characters (-, _, 0, ^, #)
// and field widths.
func Strftime(dt DateTime, format string) string {
	w := dt.wall
	var b strings.Builder
	for i := 0; i < len(format); i++ {
		c := format[i]
		if c != '%' || i+1 >= len(format) {
			b.WriteByte(c)
			continue
		}
		i++
		flag := byte(0)
		upper := false
		for i < len(format) && strings.IndexByte("-_0^#", format[i]) >= 0 {
			if format[i] == '^' {
				upper = true
			} else {
				flag = format[i]
			}
			i++
		}
		width := -1
		for i < len(format) && format[i] >= '0' && format[i] <= '9' {
			if width < 0 {
				width = 0
			}
			if width < maxFormatWidth {
				width = min(width*10+int(format[i]-'0'), maxFormatWidth)
			}
			i++
		}
		if i >= len(format) {
			b.WriteString(format[strings.LastIndexByte(format[:i], '%'):])
			break
		}
		conv := format[i]
		num := func(v, defWidth int, defPad byte) string {
			pad := defPad
			wd := defWidth
			switch flag {
			case '-':
				return strconv.Itoa(v)
			case '_':
				pad = ' '
			case '0':
				pad = '0'
			}
			if width >= 0 {
				wd = width
			}
			s := strconv.Itoa(v)
			if len(s) < wd {
				s = strings.Repeat(string(pad), wd-len(s)) + s
			}
			return s
		}
		var s string
		switch conv {
		case 'a':
			s = weekdayNames[pyWeekday(w)][:3]
		case 'A':
			s = weekdayNames[pyWeekday(w)]
		case 'b', 'h':
			s = monthNames[w.Month()][:3]
		case 'B':
			s = monthNames[w.Month()]
		case 'c':
			s = fmt.Sprintf("%s %s %2d %02d:%02d:%02d %d", weekdayNames[pyWeekday(w)][:3], monthNames[w.Month()][:3], w.Day(), w.Hour(), w.Minute(), w.Second(), w.Year())
		case 'C':
			s = num(w.Year()/100, 2, '0')
		case 'd':
			s = num(w.Day(), 2, '0')
		case 'D', 'x':
			s = fmt.Sprintf("%02d/%02d/%02d", w.Month(), w.Day(), w.Year()%100)
		case 'e':
			s = num(w.Day(), 2, ' ')
		case 'F':
			s = fmt.Sprintf("%04d-%02d-%02d", w.Year(), w.Month(), w.Day())
		case 'f':
			s = fmt.Sprintf("%06d", w.Nanosecond()/1000)
		case 'G':
			y, _ := w.ISOWeek()
			s = num(y, 1, '0')
		case 'g':
			y, _ := w.ISOWeek()
			s = num(y%100, 2, '0')
		case 'H':
			s = num(w.Hour(), 2, '0')
		case 'I':
			h := w.Hour() % 12
			if h == 0 {
				h = 12
			}
			s = num(h, 2, '0')
		case 'j':
			s = num(w.YearDay(), 3, '0')
		case 'k':
			s = num(w.Hour(), 2, ' ')
		case 'l':
			h := w.Hour() % 12
			if h == 0 {
				h = 12
			}
			s = num(h, 2, ' ')
		case 'm':
			s = num(int(w.Month()), 2, '0')
		case 'M':
			s = num(w.Minute(), 2, '0')
		case 'n':
			s = "\n"
		case 'p':
			s = "AM"
			if w.Hour() >= 12 {
				s = "PM"
			}
			if flag == '#' {
				s = strings.ToLower(s)
			}
		case 'P':
			s = "am"
			if w.Hour() >= 12 {
				s = "pm"
			}
		case 'r':
			h := w.Hour() % 12
			if h == 0 {
				h = 12
			}
			ap := "AM"
			if w.Hour() >= 12 {
				ap = "PM"
			}
			s = fmt.Sprintf("%02d:%02d:%02d %s", h, w.Minute(), w.Second(), ap)
		case 'R':
			s = fmt.Sprintf("%02d:%02d", w.Hour(), w.Minute())
		case 's':
			s = strconv.FormatInt(dt.mktime(), 10)
		case 'S':
			s = num(w.Second(), 2, '0')
		case 't':
			s = "\t"
		case 'T', 'X':
			s = fmt.Sprintf("%02d:%02d:%02d", w.Hour(), w.Minute(), w.Second())
		case 'u':
			s = strconv.Itoa(pyWeekday(w) + 1)
		case 'U':
			s = num((w.YearDay()+6-int(w.Weekday()))/7, 2, '0')
		case 'V':
			_, wk := w.ISOWeek()
			s = num(wk, 2, '0')
		case 'w':
			s = strconv.Itoa(int(w.Weekday()))
		case 'W':
			s = num((w.YearDay()+6-pyWeekday(w))/7, 2, '0')
		case 'y':
			s = num(w.Year()%100, 2, '0')
		case 'Y':
			s = num(w.Year(), 1, '0')
		case 'z':
			if dt.TZ != nil {
				s = formatOffset(dt.UTCOffset(), "")
			}
		case ':':
			if i+1 < len(format) && format[i+1] == 'z' {
				i++
				if dt.TZ != nil {
					s = formatOffset(dt.UTCOffset(), ":")
				}
			} else {
				s = "%:"
			}
		case 'Z':
			if n := dt.TZName(); n != nil {
				s = n.(string)
			}
		case '%':
			s = "%"
		default:
			s = "%" + string(conv)
		}
		if upper {
			s = strings.ToUpper(s)
		}
		b.WriteString(s)
	}
	return b.String()
}

// mktime is what glibc's %s prints for dt.timetuple(): the wall clock taken
// in the process zone (LocalZone), whatever dt's tzinfo is, with tm_isdst
// from dt.dst() choosing between standard and daylight offsets.
func (dt DateTime) mktime() int64 {
	loc := LocalZone.Loc
	wall := dt.wall
	hint := dt.isDST()
	if hint >= 0 {
		// glibc applies the offset of the requested kind even when the
		// zone is not in it at that date; find one nearby.
		for k := range 13 {
			for _, sign := range []int{1, -1} {
				ref := wall.AddDate(0, sign*k, 0).In(loc)
				if ref.IsDST() == (hint == 1) {
					_, off := ref.Zone()
					return wall.Unix() - int64(off)
				}
			}
		}
	}
	return NewDateTime(wall, &TZInfo{Kind: TZZoneInfo, Loc: loc}).Instant().Unix()
}

// strptime directive regexes, from CPython's _strptime.TimeRE (C locale).
var strptimeRE = map[byte]string{
	'd': `(?P<d>3[01]|[12]\d|0[1-9]|[1-9]| [1-9])`,
	'f': `(?P<f>[0-9]{1,6})`,
	'H': `(?P<H>2[0-3]|[0-1]\d|\d)`,
	'I': `(?P<I>1[0-2]|0[1-9]|[1-9]| [1-9])`,
	'G': `(?P<G>\d\d\d\d)`,
	'j': `(?P<j>36[0-6]|3[0-5]\d|[12]\d\d|0[1-9]\d|00[1-9]|[1-9]\d|0[1-9]|[1-9])`,
	'm': `(?P<m>1[0-2]|0[1-9]|[1-9])`,
	'M': `(?P<M>[0-5]\d|\d)`,
	'S': `(?P<S>6[0-1]|[0-5]\d|\d)`,
	'U': `(?P<U>5[0-3]|[0-4]\d|\d)`,
	'w': `(?P<w>[0-6])`,
	'u': `(?P<u>[1-7])`,
	'V': `(?P<V>5[0-3]|0[1-9]|[1-4]\d|\d)`,
	'y': `(?P<y>\d\d)`,
	'Y': `(?P<Y>\d\d\d\d)`,
	'z': `(?P<z>[+-]\d\d:?[0-5]\d(?::?[0-5]\d(?:\.\d{1,6})?)?|Z)`,
	'A': `(?P<A>monday|tuesday|wednesday|thursday|friday|saturday|sunday)`,
	'a': `(?P<a>mon|tue|wed|thu|fri|sat|sun)`,
	'B': `(?P<B>january|february|march|april|may|june|july|august|september|october|november|december)`,
	'b': `(?P<b>jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)`,
	'p': `(?P<p>am|pm)`,
	'Z': `(?P<Z>utc|gmt)`,
	'%': `%`,
}

var strptimeAliases = map[byte]string{
	'W': "U", 'c': "%a %b %d %H:%M:%S %Y", 'x': "%m/%d/%y", 'X': "%H:%M:%S",
	'e': "d", 'h': "b", 'D': "%m/%d/%y", 'T': "%H:%M:%S", 'R': "%H:%M", 'F': "%Y-%m-%d",
}

var (
	strptimeCache   sync.Map // format -> *regexp.Regexp
	strptimeWSRe    = regexp.MustCompile(`\s+`)
	strptimeSpecial = regexp.MustCompile(`([\\.^$*+?(){}\[\]|])`)
)

func compileStrptime(format string) (*regexp.Regexp, error) {
	if re, ok := strptimeCache.Load(format); ok {
		return re.(*regexp.Regexp), nil
	}
	var b strings.Builder
	b.WriteString(`(?i)^`)
	seen := map[string]bool{}
	var expand func(f string) error
	expand = func(f string) error {
		f = strptimeSpecial.ReplaceAllString(f, `\$1`)
		f = strptimeWSRe.ReplaceAllString(f, `\s+`)
		for i := 0; i < len(f); i++ {
			c := f[i]
			if c != '%' {
				b.WriteByte(c)
				continue
			}
			i++
			if i >= len(f) {
				return ValueError("stray %% in format '%s'", format)
			}
			d := f[i]
			if alias, ok := strptimeAliases[d]; ok {
				if strings.HasPrefix(alias, "%") {
					if err := expand(alias); err != nil {
						return err
					}
					continue
				}
				d = alias[0]
			}
			re, ok := strptimeRE[d]
			if !ok {
				return ValueError("'%c' is a bad directive in format '%s'", f[i], format)
			}
			if name := string(d); d != '%' && seen[name] {
				// A repeated directive must match the same text; Python
				// uses a backreference. Approximate with an unnamed group.
				re = "(?:" + re[strings.IndexByte(re, '>')+1:]
			} else if d != '%' {
				seen[name] = true
			}
			b.WriteString(re)
		}
		return nil
	}
	if err := expand(format); err != nil {
		return nil, err
	}
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, ValueError("%v", err)
	}
	strptimeCache.Store(format, re)
	return re, nil
}

// Strptime is datetime.strptime: a naive datetime unless the format has %z.
func Strptime(s, format string) (DateTime, error) {
	re, err := compileStrptime(format)
	if err != nil {
		return DateTime{}, err
	}
	loc := re.FindStringSubmatchIndex(s)
	if loc == nil {
		return DateTime{}, ValueError("time data %s does not match format %s", Repr(s), Repr(format))
	}
	if loc[1] != len(s) {
		return DateTime{}, ValueError("unconverted data remains: %s", s[loc[1]:])
	}
	g := map[string]string{}
	for i, name := range re.SubexpNames() {
		if name != "" && loc[2*i] >= 0 {
			g[name] = s[loc[2*i]:loc[2*i+1]]
		}
	}
	atoi := func(k string) int { n, _ := strconv.Atoi(strings.TrimSpace(g[k])); return n }
	year, month, day := 1900, 1, 1
	hour, minute, second, micro := 0, 0, 0, 0
	if v, ok := g["y"]; ok {
		year, _ = strconv.Atoi(v)
		if year <= 68 {
			year += 2000
		} else {
			year += 1900
		}
	}
	if _, ok := g["Y"]; ok {
		year = atoi("Y")
	}
	if _, ok := g["m"]; ok {
		month = atoi("m")
	}
	for _, k := range []string{"B", "b"} {
		if v, ok := g[k]; ok {
			for i := 1; i <= 12; i++ {
				name := monthNames[i]
				if k == "b" {
					name = name[:3]
				}
				if strings.EqualFold(name, v) {
					month = i
				}
			}
		}
	}
	if _, ok := g["d"]; ok {
		day = atoi("d")
	}
	if _, ok := g["H"]; ok {
		hour = atoi("H")
	}
	if _, ok := g["I"]; ok {
		hour = atoi("I")
		ampm := strings.ToLower(g["p"])
		switch {
		case ampm == "pm" && hour != 12:
			hour += 12
		case ampm != "pm" && hour == 12:
			hour = 0
		}
	}
	if _, ok := g["M"]; ok {
		minute = atoi("M")
	}
	if _, ok := g["S"]; ok {
		second = atoi("S")
	}
	if v, ok := g["f"]; ok {
		v += strings.Repeat("0", 6-len(v))
		micro, _ = strconv.Atoi(v)
	}
	if _, ok := g["j"]; ok {
		if _, hasM := g["m"]; !hasM {
			t := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, atoi("j")-1)
			month, day = int(t.Month()), t.Day()
		}
	}
	var tz *TZInfo
	if v, ok := g["z"]; ok {
		if strings.EqualFold(v, "Z") {
			tz = FixedTZ(0)
		} else {
			off, err := parseUTCOffset(v)
			if err != nil {
				return DateTime{}, err
			}
			tz = FixedTZ(off)
		}
	}
	if second == 61 || second == 60 {
		second = 59
	}
	if err := validDate(year, month, day); err != nil {
		return DateTime{}, err
	}
	w := time.Date(year, time.Month(month), day, hour, minute, second, micro*1000, time.UTC)
	return DateTime{wall: w, TZ: tz}, nil
}

func parseUTCOffset(v string) (int, error) {
	sign := 1
	if v[0] == '-' {
		sign = -1
	}
	v = strings.ReplaceAll(v[1:], ":", "")
	h, _ := strconv.Atoi(v[0:2])
	m, _ := strconv.Atoi(v[2:4])
	s := 0
	if len(v) >= 6 {
		s, _ = strconv.Atoi(v[4:6])
	}
	return sign * (h*3600 + m*60 + s), nil
}
