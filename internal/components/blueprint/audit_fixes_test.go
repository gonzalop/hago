package blueprint

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestExtractBlueprintMultiCodeBlockCommunityTopic(t *testing.T) {
	raw := `{
		"slug": "motion-light",
		"title": "Motion Light",
		"post_stream": {
			"posts": [{
				"cooked": "<p>First block:</p><pre><code class=\"lang-yaml\">blueprint:\n  name: Motion Light\n  domain: automation\n  input:\n    sensor:\n      name: Sensor\ntrigger: []\naction: []\n</code></pre><p>Second block:</p><pre><code class=\"lang-yaml\">example: true\n</code></pre>"
			}]
		}
	}`
	var topic communityTopic
	if err := json.Unmarshal([]byte(raw), &topic); err != nil {
		t.Fatal(err)
	}
	imp, err := extractBlueprintFromCommunityTopic(topic)
	if err != nil {
		t.Fatalf("extractBlueprintFromCommunityTopic: %v", err)
	}
	if imp.Blueprint == nil || imp.Blueprint.Name() != "Motion Light" {
		t.Fatalf("unexpected blueprint: %+v", imp)
	}
}

func TestDomainBlueprintsConcurrentAddRemoveGet(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	db := NewDomainBlueprints(DomainBlueprintsOptions{
		Hass:      h,
		ConfigDir: dir,
		Domain:    "automation",
	})

	bpData := pyval.DictOf(
		"blueprint", pyval.DictOf("name", "Test BP", "domain", "automation"),
		"trigger", pyval.NewList(),
		"action", pyval.NewList(),
	)
	bp, err := NewBlueprint(bpData, SpecOptions{ExpectedDomain: "automation", Path: "test.yaml"})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for range 20 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			_, _ = db.AddBlueprint(context.Background(), bp, "test.yaml", true)
		}()
		go func() {
			defer wg.Done()
			_, _ = db.GetBlueprint("test.yaml")
		}()
		go func() {
			defer wg.Done()
			_ = db.RemoveBlueprint("test.yaml")
		}()
	}
	wg.Wait()

	// After all goroutines finish, final RemoveBlueprint must leave cache consistent with disk.
	if _, err := db.AddBlueprint(context.Background(), bp, "test.yaml", true); err != nil {
		t.Fatal(err)
	}
	if err := db.RemoveBlueprint("test.yaml"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetBlueprint("test.yaml"); err == nil {
		t.Fatal("GetBlueprint returned deleted blueprint from stale cache")
	}
}
