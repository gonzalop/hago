package migratecheck

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/bootstrap"
	"github.com/gonzalop/hago/internal/components/automation"
	"github.com/gonzalop/hago/internal/components/blueprint"
	scriptcomp "github.com/gonzalop/hago/internal/components/script"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
)

//go:embed ha_templates.py
var haTemplatesScript string

// Template check statuses.
const (
	TemplateOK           = "ok"
	TemplateNeedsContext = "needs_context"
	TemplateCompileError = "compile_error"
	TemplateRenderError  = "render_error"
	TemplateHADiff       = "ha_diff"
)

// TemplatesReport summarizes template extraction, compilation, rendering, and
// optional live HA parity comparison.
type TemplatesReport struct {
	Total                int             `json:"total"`
	OK                   int             `json:"ok"`
	NeedsContext         int             `json:"needs_context"`
	CompileErrors        int             `json:"compile_errors"`
	RenderErrors         int             `json:"render_errors"`
	HAChecked            bool            `json:"ha_checked"`
	HADiffs              int             `json:"ha_diffs"`
	CustomTemplateErrors []string        `json:"custom_template_errors,omitempty"`
	Items                []TemplateCheck `json:"items,omitempty"`
}

// TemplateCheck holds the evaluation outcome for one unique Jinja template string.
type TemplateCheck struct {
	Template     string          `json:"template"`
	Locations    []string        `json:"locations"`
	Status       string          `json:"status"`
	CompileError string          `json:"compile_error,omitempty"`
	Result       json.RawMessage `json:"result,omitempty"`
	RenderError  string          `json:"render_error,omitempty"`
	HAResult     json.RawMessage `json:"ha_result,omitempty"`
	HAError      string          `json:"ha_error,omitempty"`
	Diff         string          `json:"diff,omitempty"`
}

var contextVarErr = regexp.MustCompile(`UndefinedError: '(trigger|this|value|value_json|repeat|wait|response|context|payload|payload_json|topic)' is undefined`)

func checkTemplates(ctx context.Context, dir string, yamlCfg *config.Config, haPython string, now time.Time, _ *slog.Logger) (TemplatesReport, error) {
	var rep TemplatesReport
	extracted := extractTemplates(dir, yamlCfg)
	rep.Total = len(extracted)

	env, cleanup, customErrs := buildTemplateEvalEnv(dir, now)
	defer cleanup()
	rep.CustomTemplateErrors = customErrs

	var haMap map[string]haRenderedItem
	if haPython != "" && len(extracted) > 0 {
		srcs := make([]string, len(extracted))
		for i, item := range extracted {
			srcs[i] = item.Template
		}
		var err error
		haMap, err = runHATemplates(ctx, haPython, dir, now, srcs)
		if err != nil {
			return rep, fmt.Errorf("ha-python template comparison: %w", err)
		}
		rep.HAChecked = true
	}

	for _, item := range extracted {
		tc := TemplateCheck{
			Template:  item.Template,
			Locations: item.Locations,
			Status:    TemplateOK,
		}
		if _, err := env.Compile(item.Template); err != nil {
			tc.Status = TemplateCompileError
			tc.CompileError = template.AsError(err).Error()
			rep.CompileErrors++
		} else {
			info, _ := env.RenderToInfo(item.Template, nil, template.RenderOptions{ParseResult: true})
			if info.Err != nil {
				msg := formatTemplateErr(info.Err)
				tc.RenderError = msg
				if isContextTemplateErr(tc.Locations, msg) {
					tc.Status = TemplateNeedsContext
					rep.NeedsContext++
				} else {
					tc.Status = TemplateRenderError
					rep.RenderErrors++
				}
			} else if b, err := pyval.JSONDumps(info.Result, pyval.JSONOptions{Indent: -1, Orjson: true}); err != nil {
				tc.Status = TemplateRenderError
				tc.RenderError = err.Error()
				rep.RenderErrors++
			} else {
				tc.Result = json.RawMessage(b)
				rep.OK++
			}
		}

		if rep.HAChecked {
			if ha, ok := haMap[item.Template]; ok {
				tc.HAResult = ha.Result
				if ha.Error != nil {
					tc.HAError = *ha.Error
				}
				if diff := compareHARender(&tc, ha); diff != "" {
					switch tc.Status {
					case TemplateOK:
						rep.OK--
					case TemplateCompileError:
						rep.CompileErrors--
					case TemplateNeedsContext:
						rep.NeedsContext--
					case TemplateRenderError:
						rep.RenderErrors--
					}
					tc.Status = TemplateHADiff
					tc.Diff = diff
					rep.HADiffs++
				}
			}
		}

		rep.Items = append(rep.Items, tc)
	}
	return rep, nil
}

type extractedTemplate struct {
	Template  string
	Locations []string
}

func extractTemplates(dir string, yamlCfg *config.Config) []extractedTemplate {
	var order []string
	bySrc := map[string]*extractedTemplate{}
	add := func(loc, src string) {
		if !template.IsTemplateString(src) {
			return
		}
		et, ok := bySrc[src]
		if !ok {
			et = &extractedTemplate{Template: src}
			bySrc[src] = et
			order = append(order, src)
		}
		if !slices.Contains(et.Locations, loc) {
			et.Locations = append(et.Locations, loc)
		}
	}

	var walk func(loc string, v any)
	walk = func(loc string, v any) {
		switch x := v.(type) {
		case *pyval.Dict:
			for i := range x.Len() {
				k, val := x.At(i)
				next := pyval.Str(k)
				if loc != "" {
					next = loc + "." + next
				}
				walk(next, val)
			}
		case *pyval.List:
			for i, it := range x.Items {
				walk(fmt.Sprintf("%s[%d]", loc, i), it)
			}
		case string:
			add(loc, x)
		}
	}

	if yamlCfg != nil {
		walk("", yamlCfg.Data)
	}

	// Also extract templates from template helper config entries.
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	entries := configentries.New(h, configentries.Options{ReadOnly: true, Log: slog.New(slog.DiscardHandler)})
	if err := entries.Load(); err == nil {
		for _, e := range entries.Entries("template", true, true) {
			walk(fmt.Sprintf("config_entry.template:%s", e.Title()), e.Options())
		}
	}

	// Also extract templates from blueprint files.
	discard := slog.New(slog.DiscardHandler)
	for _, dom := range []string{automation.Domain, scriptcomp.Domain, "template"} {
		db := blueprint.NewDomainBlueprints(blueprint.DomainBlueprintsOptions{
			ConfigDir: dir,
			Domain:    dom,
			Logger:    discard,
		})
		allBP := db.GetBlueprints()
		paths := make([]string, 0, len(allBP))
		for p := range allBP {
			paths = append(paths, p)
		}
		slices.Sort(paths)
		for _, p := range paths {
			entry := allBP[p]
			if entry.Blueprint != nil && entry.Blueprint.Data != nil {
				walk(fmt.Sprintf("blueprint/%s:%s", dom, p), entry.Blueprint.Data)
			}
		}
	}

	out := make([]extractedTemplate, 0, len(order))
	for _, src := range order {
		out = append(out, *bySrc[src])
	}
	return out
}

func buildTemplateEvalEnv(dir string, now time.Time) (*template.Env, func(), []string) {
	discard := slog.New(slog.DiscardHandler)
	evalDir, err := os.MkdirTemp("", "hago-mcheck-eval-")
	if err != nil {
		h := core.New(core.Options{ConfigDir: dir, Log: discard, Clock: core.NewManualClock(now)})
		env := template.NewProductionEnv(h, coreconfig.New(h, coreconfig.Options{}), nil)
		return env, func() {}, nil
	}
	cleanup := func() { _ = os.RemoveAll(evalDir) }

	if err := copyDirForEval(dir, evalDir); err != nil {
		h := core.New(core.Options{ConfigDir: dir, Log: discard, Clock: core.NewManualClock(now)})
		env := template.NewProductionEnv(h, coreconfig.New(h, coreconfig.Options{}), nil)
		return env, cleanup, nil
	}

	// Drop any .storage files with unsupported versions (from StorageError)
	// in the temp copy so bootstrap.Start still boots remaining entities.
	sd := filepath.Join(evalDir, storage.Dir)
	_ = os.MkdirAll(sd, 0o755)
	stRep := checkStorage(evalDir, "")
	for _, f := range stRep.Files {
		if f.Status == StorageError {
			_ = os.Remove(filepath.Join(sd, f.Key))
		}
	}
	// Ensure http binds to an ephemeral free local port without colliding.
	port := 8123
	if l, lerr := net.Listen("tcp", "127.0.0.1:0"); lerr == nil {
		port = l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
	}
	httpConf := fmt.Sprintf(`{"version":3,"minor_version":1,"key":"http","data":{"stable":{"server_port":%d,`+
		`"server_host":["127.0.0.1"],"cors_allowed_origins":["https://cast.home-assistant.io"],`+
		`"login_attempts_threshold":-1,"ip_ban_enabled":true,"ssl_profile":"intermediate_v6",`+
		`"use_x_frame_options":true,"created_at":null,"error":null,"error_message":null},`+
		`"pending":null,"yaml_migration_done":true}}`, port)
	_ = os.WriteFile(filepath.Join(sd, "http"), []byte(httpConf), 0o600)

	var customErrs []string
	ct := &template.CustomTemplates{}
	if err := ct.Load(evalDir); err != nil {
		customErrs = append(customErrs, err.Error())
	}

	clk := core.NewManualClock(now)
	in, startErr := bootstrap.Start(bootstrap.Options{
		ConfigDir: evalDir,
		HTTP:      true,
		Recorder:  false,
		Offline:   true,
		Log:       discard,
		Clock:     clk,
		Timers:    clk,
	})
	if startErr != nil {
		h := core.New(core.Options{ConfigDir: evalDir, Log: discard, Clock: clk, Timers: clk})
		env := template.NewProductionEnv(h, coreconfig.New(h, coreconfig.Options{}), nil)
		env.Loader = ct.Get
		return env, cleanup, customErrs
	}
	in.Hass.BlockTillDone()

	templates := template.NewProductionEnv(in.Hass, in.Config, in.Entities)
	templates.Loader = ct.Get
	_ = filepath.WalkDir(filepath.Join(evalDir, "custom_templates"), func(path string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".jinja") {
			return nil
		}
		if rel, rerr := filepath.Rel(filepath.Join(evalDir, "custom_templates"), path); rerr == nil {
			if src, ok := ct.Get(rel); ok {
				if _, cerr := templates.Compile(src); cerr != nil {
					customErrs = append(customErrs, fmt.Sprintf("%s: %s", rel, template.AsError(cerr).Error()))
				}
			}
		}
		return nil
	})

	fullCleanup := func() {
		in.Stop(context.Background())
		cleanup()
	}
	return templates, fullCleanup, customErrs
}

func formatTemplateErr(err error) string {
	msg := err.Error()
	if _, ok := err.(*template.Error); ok {
		return "TemplateError: " + msg
	}
	return msg
}

func isContextTemplateErr(locs []string, msg string) bool {
	if contextVarErr.MatchString(msg) {
		return true
	}
	for _, loc := range locs {
		if strings.HasPrefix(loc, "blueprint/") &&
			(strings.Contains(msg, "is undefined") || strings.Contains(msg, "LoggingUndefined")) {
			return true
		}
	}
	return false
}

type haRenderedItem struct {
	Template string          `json:"template"`
	Result   json.RawMessage `json:"result"`
	Error    *string         `json:"error"`
}

func runHATemplates(ctx context.Context, haPython, dir string, now time.Time, templates []string) (map[string]haRenderedItem, error) {
	pyBin, err := resolveHAPython(haPython)
	if err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "hago-mcheck-ha-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	scriptPath := filepath.Join(tmp, "ha_templates.py")
	if err := os.WriteFile(scriptPath, []byte(haTemplatesScript), 0o600); err != nil {
		return nil, err
	}
	outPath := filepath.Join(tmp, "out.json")
	inputBytes, err := json.Marshal(templates)
	if err != nil {
		return nil, err
	}

	args := []string{scriptPath, dir, outPath, now.UTC().Format(time.RFC3339)}
	if haCore := detectHACore(); haCore != "" {
		args = append(args, haCore)
	}
	cmd := exec.CommandContext(ctx, pyBin, args...)
	cmd.Stdin = bytes.NewReader(inputBytes)
	cmd.Env = append(os.Environ(),
		"PYTHONHASHSEED=0",
		"PYTHONPYCACHEPREFIX="+filepath.Join(tmp, "pycache"),
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}

	raw, err := os.ReadFile(outPath)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Templates []haRenderedItem `json:"templates"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	out := make(map[string]haRenderedItem, len(payload.Templates))
	for _, it := range payload.Templates {
		out[it.Template] = it
	}
	return out, nil
}

func resolveHAPython(spec string) (string, error) {
	info, err := os.Stat(spec)
	if err != nil {
		return "", fmt.Errorf("invalid -ha-python %q: %w", spec, err)
	}
	if !info.IsDir() {
		return spec, nil
	}
	for _, rel := range []string{"bin/python3", "bin/python"} {
		cand := filepath.Join(spec, rel)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand, nil
		}
	}
	return "", fmt.Errorf("no python interpreter found in venv %q", spec)
}

func detectHACore() string {
	if v := os.Getenv("HA_CORE"); v != "" {
		return v
	}
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	for d := cwd; d != "" && d != string(filepath.Separator); d = filepath.Dir(d) {
		cand := filepath.Join(d, "scratch", "github.com", "home-assistant", "core")
		if fi, err := os.Stat(filepath.Join(cand, "homeassistant")); err == nil && fi.IsDir() {
			return cand
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	return ""
}

func compareHARender(tc *TemplateCheck, ha haRenderedItem) string {
	if tc.CompileError != "" {
		if ha.Error != nil {
			return fmt.Sprintf("compile error %q vs HA %q", tc.CompileError, *ha.Error)
		}
		return fmt.Sprintf("compile error %q vs HA result %s", tc.CompileError, string(ha.Result))
	}
	if tc.RenderError != "" {
		if ha.Error == nil {
			return fmt.Sprintf("hago error %q vs HA result %s", tc.RenderError, string(ha.Result))
		}
		if tc.RenderError != *ha.Error {
			return fmt.Sprintf("error %q vs HA %q", tc.RenderError, *ha.Error)
		}
		return ""
	}
	if ha.Error != nil {
		return fmt.Sprintf("hago result %s vs HA error %q", string(tc.Result), *ha.Error)
	}
	gv, err1 := pyval.FromJSON(tc.Result)
	wv, err2 := pyval.FromJSON(ha.Result)
	if err1 != nil || err2 != nil {
		if string(tc.Result) != string(ha.Result) {
			return fmt.Sprintf("result %s vs HA %s", string(tc.Result), string(ha.Result))
		}
		return ""
	}
	if pyval.Repr(gv) != pyval.Repr(wv) {
		return fmt.Sprintf("result %s vs HA %s", pyval.Repr(gv), pyval.Repr(wv))
	}
	return ""
}
