// Package awesomeversion is a port of the AwesomeVersion Python library
// (25.8.0), which Home Assistant's version() template function returns:
// version strategy detection, sections, modifiers and comparisons.
//
// Its regular expressions run on internal/pyre, so \d and \w match what
// Python's re matches.
package awesomeversion

import (
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"unicode"

	"github.com/gonzalop/hago/internal/pyre"
)

// Strategy is AwesomeVersionStrategy.
type Strategy string

// The strategies, with their AwesomeVersionStrategy values.
const (
	BuildVer         Strategy = "BuildVer"
	CalVer           Strategy = "CalVer"
	HexVer           Strategy = "HexVer"
	SemVer           Strategy = "SemVer"
	SimpleVer        Strategy = "SimpleVer"
	PEP440           Strategy = "PEP 440"
	Unknown          Strategy = "unknown"
	SpecialContainer Strategy = "SpecialContainer"
)

// Name is the enum member name (AwesomeVersionStrategy.<Name>).
func (s Strategy) Name() string {
	switch s {
	case PEP440:
		return "PEP440"
	case SpecialContainer:
		return "SPECIALCONTAINER"
	}
	return strings.ToUpper(string(s))
}

const (
	reCalVer  = `(\d{2}|\d{4})\.\d{1,2}?(\.?\d{1,2}?\.?)?(\.\d)?(\d*(\w+\d+)?)`
	reSemVer  = `(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-((?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?(?:\+([0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*))?`
	rePEP440  = `([1-9][0-9]*!)?(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*))*([-_\.]?(?:alpha|beta|c|pre|preview|a|b|rc)(0|[1-9][0-9]*))?([-_\.]?(?:post|r|rev)(0|[1-9][0-9]*))?([-_\.]?(?:d|dev)(0|[1-9][0-9]*))?(?:\+([a-z0-9]+(?:[-_\.][a-z0-9]+)*))?`
	reSimple  = `[vV]?((\d+)(\.\d+)+)`
	reSpecial = `(?:latest|dev|stable|beta)`
)

func mustCompile(p string) *pyre.Regexp {
	re, err := pyre.Compile(p, 0)
	if err != nil {
		panic(err)
	}
	return re
}

func full(p string) *pyre.Regexp { return mustCompile("^" + p + "$") }

var (
	reIsSingleDigit      = mustCompile(`^\d$`)
	reDigit              = mustCompile(`[a-z]*(\d+)[a-z]*`)
	reModifier           = mustCompile(`^((?:\d+\-|\d|))(([a-z]+)\.?(\d*))$`)
	reCompoundModifier   = mustCompile(`^([a-z]+)(\d*)-.*$`)
	reModifierCompound   = mustCompile(`^([a-z]+)(\d*)$`)
	reDigits             = mustCompile(`(\d+)`)
	semverPattern        = full(reSemVer)
	simplePattern        = full(reSimple)
	versionStrategyOrder = []struct {
		s  Strategy
		re *pyre.Regexp
	}{
		{BuildVer, full(`\d+`)},
		{CalVer, full(reCalVer)},
		{HexVer, full(`0x[A-Fa-f0-9]+`)}, // validate (int(value, 16)) always passes
		{SemVer, semverPattern},
		{SpecialContainer, full(reSpecial)},
		{SimpleVer, simplePattern},
		{PEP440, full(rePEP440)},
	}
)

// match is re.match; a regex timeout counts as no match.
func match(re *pyre.Regexp, s string) *pyre.Match {
	m, _ := re.Match(s)
	return m
}

// group is m.group(i), nil for a group that did not participate.
func group(m *pyre.Match, i int) *string {
	s, ok := m.Group(i)
	if !ok {
		return nil
	}
	return &s
}

// Version is an AwesomeVersion.
type Version struct {
	raw     string // the str value (what str methods see)
	version string // _version

	strategy     Strategy
	modifier     *string
	modifierType *string
	sections     int
}

// New is AwesomeVersion(value) for a value already converted with str().
func New(s string) *Version {
	v := &Version{raw: s, version: strings.TrimSuffix(strings.TrimFunc(s, isPySpace), ".")}
	v.strategy = v.findStrategy()
	v.modifier = v.findModifier()
	v.modifierType = v.findModifierType()
	v.sections = v.findSections()
	return v
}

// Copy is AwesomeVersion(other_awesome_version).
func (v *Version) Copy() *Version { return New(v.version) }

// Raw is the str value: str.__new__'s argument, before stripping.
func (v *Version) Raw() string { return v.raw }

// String is str(version).
func (v *Version) String() string { return v.version }

// Repr is repr(version).
func (v *Version) Repr() string {
	return fmt.Sprintf("<AwesomeVersion %s '%s'>", v.strategy, v.Str())
}

// Prefix is the "v", "V", "v." or "V." the version starts with, if any.
func (v *Version) Prefix() *string {
	for _, p := range []string{"v", "V", "v.", "V."} {
		if strings.HasPrefix(v.version, p) {
			return &p
		}
	}
	return nil
}

// Str is the string property: the version without its prefix.
func (v *Version) Str() string {
	if p := v.Prefix(); p != nil {
		return v.version[len(*p):]
	}
	return v.version
}

// Strategy is the version strategy.
func (v *Version) Strategy() Strategy { return v.strategy }

// Valid reports a known strategy.
func (v *Version) Valid() bool { return v.strategy != Unknown }

// Simple reports a SimpleVer-shaped string.
func (v *Version) Simple() bool { return match(simplePattern, v.Str()) != nil }

// Modifier is the modifier ("beta1", "rc", ...), nil if none.
func (v *Version) Modifier() *string { return v.modifier }

// ModifierType is the modifier's letters ("beta", "rc", ...), nil if none.
func (v *Version) ModifierType() *string { return v.modifierType }

// Sections is the number of sections.
func (v *Version) Sections() int { return v.sections }

func (v *Version) findStrategy() Strategy {
	s := v.Str()
	if s != "" {
		switch {
		case s == "latest" || s == "dev" || s == "stable" || s == "beta":
			return SpecialContainer
		case strings.HasPrefix(s, "0x") && len(s) > 2:
			if strings.Trim(s[2:], "0123456789ABCDEFabcdef") == "" {
				return HexVer
			}
		case isDigits(s):
			return BuildVer
		}
	}
	for _, d := range versionStrategyOrder {
		if match(d.re, s) != nil {
			return d.s
		}
	}
	return Unknown
}

func (v *Version) findModifier() *string {
	if v.strategy == SpecialContainer || v.strategy == HexVer {
		return nil
	}
	var cached, modifier *string
	if v.strategy == SemVer {
		if m := match(semverPattern, v.Str()); m != nil {
			cached = group(m, 4)
			modifier = cached
		}
	} else {
		parts := strings.Split(v.Str(), ".")
		modifier = &parts[len(parts)-1]
	}
	if modifier == nil || *modifier == "" {
		return nil
	}
	if m := match(reModifier, *modifier); m != nil {
		cached = group(m, 2)
	}
	return cached
}

func (v *Version) findModifierType() *string {
	if v.strategy == HexVer {
		return nil
	}
	modifier := ""
	if v.modifier != nil {
		modifier = *v.modifier
	}
	if m := match(reModifier, modifier); m != nil {
		return group(m, 3)
	}
	if m := match(reCompoundModifier, modifier); m != nil {
		return group(m, 1)
	}
	return nil
}

func (v *Version) findSections() int {
	switch v.strategy {
	case SemVer:
		return 3
	case HexVer, SpecialContainer, BuildVer:
		return 1
	}
	n := 0
	for p := range strings.SplitSeq(v.Str(), ".") {
		if p != "" && (v.modifier == nil || p != *v.modifier) {
			n++
		}
	}
	return n
}

// Section is section(idx): the number in that section, 0 if none. A
// negative idx counts from the end, as Python list indexing does; one
// before the first section is an error (IndexError).
func (v *Version) Section(idx int) (*big.Int, error) {
	n, err := v.section(idx)
	if n == nil {
		n = new(big.Int)
	}
	return n, err
}

func (v *Version) section(idx int) (*big.Int, error) {
	s := v.Str()
	switch v.strategy {
	case HexVer:
		if idx == 0 {
			n, _ := new(big.Int).SetString(s[2:], 16)
			return n, nil
		}
		return nil, nil
	case BuildVer:
		if idx == 0 {
			n, _ := pyInt(s)
			return n, nil
		}
		return nil, nil
	}
	if v.sections < idx+1 {
		return nil, nil
	}
	parts := strings.Split(s, ".")
	if idx >= len(parts) {
		return nil, nil
	}
	if idx < 0 {
		if idx += len(parts); idx < 0 {
			return nil, errors.New("list index out of range")
		}
	}
	if m := match(reDigit, parts[idx]); m != nil {
		if g := group(m, 1); g != nil {
			n, _ := pyInt(*g)
			return n, nil
		}
	}
	return nil, nil
}

var (
	majorStrategies     = []Strategy{SemVer, CalVer, SimpleVer, PEP440, BuildVer}
	versionedStrategies = majorStrategies[:4]
)

func (v *Version) versionSection(idx int, valid []Strategy) *Version {
	if !slices.Contains(valid, v.strategy) || idx > 0 && v.sections < idx+1 {
		return nil
	}
	n, _ := v.Section(idx)
	return New(n.String())
}

// Major is the major version (the year for CalVer), nil if it has none.
func (v *Version) Major() *Version { return v.versionSection(0, majorStrategies) }

// Minor is the minor version, nil if it has none.
func (v *Version) Minor() *Version { return v.versionSection(1, versionedStrategies) }

// Patch is the patch (micro) version, nil if it has none.
func (v *Version) Patch() *Version { return v.versionSection(2, versionedStrategies) }

func (v *Version) modifierOr(sub, fallback string) bool {
	if v.modifier != nil && *v.modifier != "" {
		return strings.Contains(*v.modifier, sub)
	}
	return fallback != "" && strings.Contains(v.Str(), fallback)
}

// Alpha reports an alpha version.
func (v *Version) Alpha() bool { return v.modifierOr("a", "") }

// Beta reports a beta version.
func (v *Version) Beta() bool { return v.modifierOr("b", "beta") }

// Dev reports a dev version.
func (v *Version) Dev() bool { return v.modifierOr("d", "dev") }

// ReleaseCandidate reports a release candidate.
func (v *Version) ReleaseCandidate() bool { return v.modifierOr("rc", "rc") }

// CompareError is AwesomeVersionCompareException.
type CompareError struct{ Msg string }

func (e *CompareError) Error() string { return e.Msg }

// Equal is ==: the prefix-less strings match.
func (v *Version) Equal(o *Version) bool { return v.Str() == o.Str() }

// Less is <.
func (v *Version) Less(o *Version) (bool, error) {
	if v.Str() == o.Str() {
		return false, nil
	}
	if err := v.comparable(o); err != nil {
		return false, err
	}
	return compareVersions(o, v), nil
}

// Greater is >.
func (v *Version) Greater(o *Version) (bool, error) {
	if v.Str() == o.Str() {
		return false, nil
	}
	if err := v.comparable(o); err != nil {
		return false, err
	}
	return compareVersions(v, o), nil
}

// LessEqual is <=.
func (v *Version) LessEqual(o *Version) (bool, error) {
	if v.Equal(o) {
		return true, nil
	}
	return v.Less(o)
}

// GreaterEqual is >=.
func (v *Version) GreaterEqual(o *Version) (bool, error) {
	if v.Equal(o) {
		return true, nil
	}
	return v.Greater(o)
}

// InRange is in_range(lowest, highest).
func (v *Version) InRange(lowest, highest *Version) (bool, error) {
	if ok, err := lowest.LessEqual(v); !ok || err != nil {
		return false, err
	}
	return v.LessEqual(highest)
}

// Diff is diff(other): which parts changed.
type Diff struct{ Major, Minor, Patch, Modifier, Strategy bool }

// Diff is version.diff(other).
func (v *Version) Diff(o *Version) Diff {
	str := func(x *Version) string {
		if x == nil {
			return "None"
		}
		return x.String()
	}
	return Diff{
		Major:    str(v.Major()) != str(o.Major()),
		Minor:    str(v.Minor()) != str(o.Minor()),
		Patch:    str(v.Patch()) != str(o.Patch()),
		Modifier: !equalPtr(v.modifier, o.modifier),
		Strategy: v.strategy != o.strategy,
	}
}

func equalPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (v *Version) comparable(o *Version) error {
	if v.strategy == Unknown || o.strategy == Unknown {
		return &CompareError{Msg: fmt.Sprintf("Can't compare <%s %s> and <%s %s>", v.strategy, v.version, o.strategy, o.Str())}
	}
	return nil
}

// tri is a compare handler's answer: decided (ok) or not.
type tri struct{ v, ok bool }

var undecided = tri{}

func decided(v bool) tri { return tri{v, true} }

func compareVersions(a, b *Version) bool {
	for _, h := range []func(a, b *Version) tri{handlerContainer, handlerSimple, handlerSections, handlerSemverModifier} {
		if r := h(a, b); r.ok {
			return r.v
		}
	}
	return false
}

var containerOrder = map[string]int{"stable": 1, "beta": 2, "latest": 3, "dev": 4}

func handlerContainer(a, b *Version) tri {
	if a.strategy == SpecialContainer {
		if b.strategy != SpecialContainer {
			return decided(true)
		}
		return decided(containerOrder[a.Str()] > containerOrder[b.Str()])
	}
	if b.strategy == SpecialContainer {
		return decided(false)
	}
	return undecided
}

func handlerSimple(a, b *Version) tri {
	if a.Simple() && b.Simple() {
		return compareBaseSections(a, b)
	}
	return undecided
}

func handlerSections(a, b *Version) tri {
	if r := compareBaseSections(a, b); r.ok {
		return r
	}
	return compareModifierSection(a, b)
}

func compareBaseSections(a, b *Version) tri {
	for i := range max(a.sections, b.sections) {
		x, _ := a.Section(i)
		y, _ := b.Section(i)
		if c := x.Cmp(y); c != 0 {
			return decided(c > 0)
		}
	}
	return undecided
}

var sectionModifiers = map[string]int{"rc": 3, "beta": 2, "b": 2, "alpha": 1, "a": 1, "dev": 0, "d": 0}

func lastSection(s string) string { return s[strings.LastIndexByte(s, '.')+1:] }

func compareModifierSection(a, b *Version) tri {
	if a.modifier == nil && b.modifier != nil {
		return decided(true)
	}
	if a.modifier == nil || b.modifier == nil {
		return undecided
	}
	ma, mb := match(reModifier, lastSection(a.Str())), match(reModifier, lastSection(b.Str()))
	if ma != nil && mb != nil {
		ta, _ := ma.Group(3)
		tb, _ := mb.Group(3)
		if ta == tb {
			na, _ := ma.Group(4)
			nb, _ := mb.Group(4)
			return decided(intOr0(na).Cmp(intOr0(nb)) > 0)
		}
		pa, okA := sectionModifiers[ta]
		pb, okB := sectionModifiers[tb]
		if okA && okB {
			return decided(pa > pb)
		}
		return decided(ta > tb)
	}
	if match(reIsSingleDigit, *a.modifier) != nil && match(reIsSingleDigit, *b.modifier) != nil {
		return decided(intOr0(*a.modifier).Cmp(intOr0(*b.modifier)) > 0)
	}
	return undecided
}

var semverModifiers = map[string]int{"dev": 0, "alpha": 1, "beta": 2, "rc": 3}

// modifierInfo is _extract_modifier_info: the modifier number and the
// whole SemVer pre-release part.
func modifierInfo(s string) (num, full *string) {
	m := match(semverPattern, s)
	if m == nil {
		return nil, nil
	}
	full = group(m, 4)
	if full == nil {
		return nil, nil
	}
	if mm := match(reModifier, *full); mm != nil {
		return group(mm, 4), full
	}
	if cm := match(reCompoundModifier, *full); cm != nil {
		return group(cm, 2), full
	}
	return nil, full
}

func compareModifierTypes(a, b string) bool {
	pa, okA := semverModifiers[a]
	pb, okB := semverModifiers[b]
	if okA && okB {
		return pa > pb
	}
	return a > b
}

func compareCompoundParts(a, b string) tri {
	ma, mb := match(reModifierCompound, a), match(reModifierCompound, b)
	if ma != nil && mb != nil {
		ta, _ := ma.Group(1)
		na, _ := ma.Group(2)
		tb, _ := mb.Group(1)
		nb, _ := mb.Group(2)
		if ta != tb {
			return decided(compareModifierTypes(ta, tb))
		}
		if na != "" && nb != "" {
			if c := intOr0(na).Cmp(intOr0(nb)); c != 0 {
				return decided(c > 0)
			}
		}
		return undecided
	}
	da, _ := reDigits.FindAll(a, 0)
	db, _ := reDigits.FindAll(b, 0)
	if len(da) > 0 && len(db) > 0 {
		x, _ := da[0].Group(1)
		y, _ := db[0].Group(1)
		if c := intOr0(x).Cmp(intOr0(y)); c != 0 {
			return decided(c > 0)
		}
	}
	return undecided
}

func compareCompoundModifiers(a, b string) tri {
	pa, pb := strings.Split(a, "-")[1:], strings.Split(b, "-")[1:]
	for i := 0; i < len(pa) && i < len(pb); i++ {
		if r := compareCompoundParts(pa[i], pb[i]); r.ok {
			return r
		}
	}
	if len(pa) != len(pb) {
		return decided(len(pa) > len(pb))
	}
	return undecided
}

func handlerSemverModifier(a, b *Version) tri {
	if a.strategy != SemVer && b.strategy != SemVer || a.modifierType == nil || b.modifierType == nil {
		return undecided
	}
	if *a.modifierType != *b.modifierType {
		pa, okA := semverModifiers[*a.modifierType]
		pb, okB := semverModifiers[*b.modifierType]
		if okA && okB {
			return decided(pa > pb)
		}
	}
	numA, fullA := modifierInfo(a.Str())
	numB, fullB := modifierInfo(b.Str())
	hasA, hasB := numA != nil && *numA != "", numB != nil && *numB != ""
	result := undecided
	switch {
	case hasA && hasB:
		if c := intOr0(*numA).Cmp(intOr0(*numB)); c != 0 {
			result = decided(c > 0)
		}
	case hasA:
		result = decided(false)
	case hasB:
		result = decided(true)
	}
	if !result.ok && fullA != nil && *fullA != "" && fullB != nil && *fullB != "" {
		result = compareCompoundModifiers(*fullA, *fullB)
	}
	return decided(result.ok && result.v)
}

// isDigits is str.isdigit (Unicode decimal digits; hago does not count
// the superscripts Python also accepts).
func isDigits(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return !unicode.IsDigit(r) }) < 0
}

// pyInt is int(s) for a string of Unicode decimal digits.
func pyInt(s string) (*big.Int, bool) {
	var b strings.Builder
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return nil, false
		}
		// Decimal digits come in runs of ten starting at zero.
		zero := r
		for unicode.IsDigit(zero - 1) {
			zero--
		}
		b.WriteByte(byte('0' + (r-zero)%10))
	}
	return new(big.Int).SetString(b.String(), 10)
}

func intOr0(s string) *big.Int {
	if n, ok := pyInt(s); ok {
		return n
	}
	return new(big.Int)
}

// isPySpace is str.strip()'s whitespace.
func isPySpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}
