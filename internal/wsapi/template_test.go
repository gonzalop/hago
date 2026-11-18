package wsapi

import (
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/core"
)

// Cases from test_render_template_* in HA's websocket_api tests.
func TestRenderTemplate(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	_ = e.h.States.Set("light.test", "on", nil, core.SetOptions{})

	c.send(`{"id":1,"type":"render_template","template":"State is: {{ states('light.test') }}"}`)
	c.expect(`{"id":1,"type":"result","success":true,"result":null}`)
	listeners := `"listeners":{"all":false,"entities":["light.test"],"domains":[],"time":false}`
	c.expect(`{"id":1,"type":"event","event":{"result":"State is: on",` + listeners + `}}`)
	_ = e.h.States.Set("light.test", "off", nil, core.SetOptions{})
	c.expect(`{"id":1,"type":"event","event":{"result":"State is: off",` + listeners + `}}`)

	c.send(`{"id":2,"type":"render_template","timeout":10,"variables":{"test":{"value":"hello"}},"template":"{{ test.value }}"}`)
	c.expect(`{"id":2,"type":"result","success":true,"result":null}`)
	c.expect(`{"id":2,"type":"event","event":{"result":"hello","listeners":{"all":false,"entities":[],"domains":[],"time":false}}}`)

	c.send(`{"id":3,"type":"render_template","timeout":0.000001,"template":"{% for a in range(10000) %}{% for b in range(10000) %}{{ '' }}{% endfor %}{% endfor %}"}`)
	if got := c.recv(); !strings.Contains(got, `"code":"template_error","message":"Exceeded maximum execution time of 1e-06s"`) {
		t.Errorf("timeout: %s", got)
	}

	c.send(`{"id":4,"type":"render_template","template":"{{ states | count }} {{ now().year > 2000 }}"}`)
	c.expect(`{"id":4,"type":"result","success":true,"result":null}`)
	c.expect(`{"id":4,"type":"event","event":{"result":"1 True","listeners":{"all":true,"entities":[],"domains":[],"time":true}}}`)

	c.send(`{"id":5,"type":"unsubscribe_events","subscription":1}`)
	c.expect(`{"id":5,"type":"result","success":true,"result":null}`)
}

func TestRenderTemplateErrors(t *testing.T) {
	const (
		funcErr1 = `{"id":1,"type":"event","event":{"error":"'my_unknown_func' is undefined","level":"ERROR"}}`
		funcErr2 = `{"id":1,"type":"event","event":{"error":"UndefinedError: 'my_unknown_func' is undefined","level":"ERROR"}}`
		varWarn  = `{"id":1,"type":"event","event":{"error":"'my_unknown_var' is undefined","level":"WARNING"}}`
		varErr   = `{"id":1,"type":"event","event":{"error":"UndefinedError: 'my_unknown_var' is undefined","level":"ERROR"}}`
		filter   = `{"id":1,"type":"event","event":{"error":"TemplateAssertionError: No filter named 'unknown_filter'.","level":"ERROR"}}`
		result   = `{"id":1,"type":"result","success":true,"result":null}`
	)
	for _, tc := range []struct {
		tpl  string
		want []string
	}{
		{"{{ my_unknown_func() + 1 }}", []string{funcErr1, funcErr2, result, funcErr1, funcErr2}},
		{"{{ my_unknown_var }}", []string{varWarn, result, varWarn,
			`{"id":1,"type":"event","event":{"result":"","listeners":{"all":false,"entities":[],"domains":[],"time":false}}}`}},
		{"{{ my_unknown_var + 1 }}", []string{varErr, result, varErr}},
		{"{{ now() | unknown_filter }}", []string{filter, result, filter}},
	} {
		t.Run(tc.tpl, func(t *testing.T) {
			c := newEnv(t).login(t)
			c.send(`{"id":1,"type":"render_template","report_errors":true,"template":"` + tc.tpl + `"}`)
			for _, w := range tc.want {
				c.expect(w)
			}
		})
	}
}

func TestRenderTemplateDelayedError(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	_ = e.h.States.Set("sensor.test", "on", nil, core.SetOptions{})
	c.send(`{"id":1,"type":"render_template","report_errors":true,` +
		`"template":"{% if states.sensor.test.state %}on{% else %}{{ explode + 1 }}{% endif %}"}`)
	c.expect(`{"id":1,"type":"result","success":true,"result":null}`)
	c.expect(`{"id":1,"type":"event","event":{"result":"on","listeners":{"all":false,"entities":["sensor.test"],"domains":[],"time":false}}}`)
	e.h.States.Remove("sensor.test", nil)
	c.expect(`{"id":1,"type":"event","event":{"error":"'None' has no attribute 'state'","level":"WARNING"}}`)
	c.expect(`{"id":1,"type":"event","event":{"error":"UndefinedError: 'explode' is undefined","level":"ERROR"}}`)

	c.send(`{"id":2,"type":"render_template","template":"{{ float(states.sensor.foo.state) + 1 }}"}`)
	c.expect(`{"id":2,"type":"result","success":true,"result":null}`)
	_ = e.h.States.Set("sensor.foo", "2", nil, core.SetOptions{})
	c.expect(`{"id":2,"type":"event","event":{"result":3.0,"listeners":{"all":false,"entities":["sensor.foo"],"domains":[],"time":false}}}`)
}
