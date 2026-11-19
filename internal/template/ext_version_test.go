package template

import "testing"

// TestVersion checks AwesomeVersion's str-subclass behavior in templates
// against Jinja2 3.1.6 with awesomeversion 25.8.0.
func TestVersion(t *testing.T) {
	env := NewHAEnv()
	for _, c := range []struct{ tpl, out, err string }{
		{"{{ version('v1.2.3').major }}|{{ version('v1.2.3').minor }}|{{ version('1.2').patch }}", "1|2|None", ""},
		{"{{ version('v1.2.3') }}|{{ version('v1.2.3') | length }}|{{ version(' 1.0. ') | length }}", "v1.2.3|6|6", ""},
		{"{{ version('1.2.3-beta1').modifier }}|{{ version('1.2.3-beta1').modifier_type }}|{{ version('1.2.3-beta1').beta }}", "beta1|beta|True", ""},
		{"{{ version('2021.1.0').strategy }}|{{ version('2021.1.0').strategy.value }}|{{ version('2021.1.0').strategy == 'CalVer' }}", "AwesomeVersionStrategy.CALVER|CalVer|True", ""},
		{"{{ version('1.2.3') ~ '!' }}|{{ version('1.2.3') + 'x' }}|{{ 'x' + version('1.2.3') }}", "1.2.3!|1.2.3x|x1.2.3", ""},
		{"{{ version('1.2.3').split('.') }}|{{ '2' in version('1.2.3') }}|{{ version('1.2.3')[0] }}", "['1', '2', '3']|True|1", ""},
		{"{{ version('1.2.3') - '1.3.0' }}|{{ (version('1.2.3') - '1.3.0').minor }}", "AwesomeVersionDiff(major=False, minor=True, patch=True, modifier=False, strategy=False)|True", ""},
		{"{{ version('1.2.3').section(1) }}|{{ version('1.2.3').section(-1) }}|{{ version('1.2.3').in_range('1.0', '2.0') }}", "2|3|True", ""},
		{"{{ ['1.10', '1.9', '1.2.3'] | map('version') | sort | list }}", "[<AwesomeVersion SimpleVer '1.10'>, <AwesomeVersion SemVer '1.2.3'>, <AwesomeVersion SimpleVer '1.9'>]", ""},
		{"{{ ['1.10', '1.9', '1.2.3'] | map('version') | max }}", "1.9", ""},
		{"{{ version('1.0') < 2 }}|{{ 1.5 < version('2.0') }}|{{ version('1.0') == '1.0' }}|{{ '1.0' == version('v1.0') }}", "True|True|True|True", ""},
		{"{{ {version('v1.0'): 1}['1.0'] }}", "1", ""},
		{"{{ [version('1.0')] }}|{{ version('1.0').diff('2.0') }}", "[<AwesomeVersion SimpleVer '1.0'>]|AwesomeVersionDiff(major=True, minor=False, patch=False, modifier=False, strategy=False)", ""},
		{"{{ version('1.0') < none }}", "", "AwesomeVersionCompareException: Not a valid AwesomeVersion object"},
		{"{{ version('abc') > '1.0' }}", "", "AwesomeVersionCompareException: Can't compare <unknown abc> and <SimpleVer 1.0>"},
		{"{{ version('1.2.3').section(-5) }}", "", "IndexError: list index out of range"},
		{"{{ version(1.5) }}|{{ version(none) }}|{{ version(version('v2.0.')) }}|{{ version(version('v2.0.')) | length }}", "1.5|None|v2.0|4", ""},
		{"{{ version('1.0') }}|{{ version('') is true }}|{{ 'yes' if version('') else 'no' }}", "1.0|False|no", ""},
	} {
		got, _, err := env.RenderHA(c.tpl, nil, RenderOptions{})
		switch {
		case c.err != "":
			if err == nil || err.Error() != c.err {
				t.Errorf("%s: got %v, %v; want error %s", c.tpl, got, err, c.err)
			}
		case err != nil || got != c.out:
			t.Errorf("%s: got %v, %v; want %s", c.tpl, got, err, c.out)
		}
	}
}
