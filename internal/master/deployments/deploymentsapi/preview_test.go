package deploymentsapi_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/deployments/deploymentsapi"
	"github.com/analitika-tech/mylab/protocol"
)

// A preview's JSON has [] for no item, never null; null for a removed
// service's image, an unsaved file's revision, and a known digest's error.
func TestPreviewOf(t *testing.T) {
	b, err := json.Marshal(deploymentsapi.PreviewOf("st", deployments.Preview{StackPreview: protocol.StackPreview{
		Services: []protocol.ServicePreview{
			{Name: "hello_old", Action: protocol.PreviewRemove, Restart: protocol.RestartNo},
			{Name: "hello_web", Action: protocol.PreviewUnchanged, Restart: protocol.RestartNo,
				Image: &protocol.ImagePreview{Image: "whoami:v1", Digest: new("sha256:aaa")}},
		},
		Configs: []protocol.ObjectPreview{{Name: "hello_app_0123456789ab", Action: protocol.PreviewKeep, Reason: "used"}},
	}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"revision_number":null`, `"networks":[]`, `"secrets":[]`, `"warnings":[]`,
		`"reasons":[],"changes":[],"image":null`, `"digest":"sha256:aaa","tag_moved":false,"error":null`,
		`{"name":"hello_app_0123456789ab","action":"keep","reason":"used"}`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the JSON doesn't have %s: %s", want, b)
		}
	}
}
