package template

import (
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
)

// Python's dunder attributes of the builtin types (CPython 3.14 dir()),
// minus object's. Jinja's sandbox only blocks an underscore attribute the
// object has; a missing one falls back to item lookup, so
// {{ value_json._id }} reads the "_id" key.
var (
	objectDunders = dunderSet("class delattr dir doc eq format ge getattribute getstate gt hash init init_subclass le lt ne new reduce reduce_ex repr setattr sizeof str subclasshook")
	numberDunders = "abs add bool ceil divmod float floor floordiv getnewargs int mod mul neg pos pow radd rdivmod rfloordiv rmod rmul round rpow rsub rtruediv sub truediv trunc"
	intDunders    = numberDunders + " and index invert lshift or rand rlshift ror rrshift rshift rxor xor"
	dateDunders   = "add radd replace rsub sub"
	typeDunders   = map[string]map[string]bool{
		"NoneType":  dunderSet("bool"),
		"bool":      dunderSet(intDunders),
		"int":       dunderSet(intDunders),
		"float":     dunderSet(numberDunders + " getformat"),
		"complex":   dunderSet("abs add bool complex getnewargs mul neg pos pow radd rmul rpow rsub rtruediv sub truediv"),
		"str":       dunderSet("add contains getitem getnewargs iter len mod mul rmod rmul"),
		"bytes":     dunderSet("add buffer bytes contains getitem getnewargs iter len mod mul rmod rmul"),
		"list":      dunderSet("add class_getitem contains delitem getitem iadd imul iter len mul reversed rmul setitem"),
		"tuple":     dunderSet("add class_getitem contains getitem getnewargs iter len mul rmul"),
		"dict":      dunderSet("class_getitem contains delitem getitem ior iter len or reversed ror setitem"),
		"set":       dunderSet("and class_getitem contains iand ior isub iter ixor len or rand ror rsub rxor sub xor"),
		"frozenset": dunderSet("and class_getitem contains iter len or rand ror rsub rxor sub xor"),
		"datetime":  dunderSet(dateDunders),
		"date":      dunderSet(dateDunders),
		"time":      dunderSet("replace"),
		"timedelta": dunderSet("abs add bool divmod floordiv mod mul neg pos radd rdivmod rfloordiv rmod rmul rsub rtruediv sub truediv"),
	}
)

func dunderSet(names string) map[string]bool {
	m := map[string]bool{}
	for n := range strings.FieldsSeq(names) {
		m["__"+n+"__"] = true
	}
	return m
}

// hasPrivateAttr reports whether x has the underscore attribute name.
// Objects hago defines (states, loop, namespaces...) are assumed to have
// any of them, which blocks them as before.
func hasPrivateAttr(x any, name string) bool {
	dunders, native := typeDunders[pyval.TypeName(x)]
	if !native {
		return true
	}
	return objectDunders[name] || dunders[name]
}
