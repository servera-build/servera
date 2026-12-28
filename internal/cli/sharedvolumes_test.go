package cli

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// sharedShop is the shop with web, whose volume uploads the worker uses too, and api with a volume. It
// returns what was sent to add a volume.
func sharedShop(t *testing.T) (added *map[string]any, sent *[]string) {
	t.Helper()
	const users = `"users":[{"serviceId":"s1","mountPath":"/srv"},{"serviceId":"s3","mountPath":"/data"}]`
	webs := func(at string) string {
		return `{"id":"v1","name":"uploads","serviceId":"s1","mountPath":"` + at + `",` + users + `}`
	}
	volumes := map[string]string{
		"s1": webs("/srv") + `,{"id":"v3","name":"cache","serviceId":"s1","mountPath":"/cache"}`,
		"s2": `{"id":"v2","name":"cache","serviceId":"s2","mountPath":"/cache"}`,
		"s3": webs("/data"),
	}
	added = &map[string]any{}
	sent = installation(t, func(method, path string, body map[string]any) (int, string) {
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/services/"), "/volumes")
		switch {
		case strings.HasSuffix(path, "/canvas"):
			var out []string
			for id, name := range map[string]string{"s1": "web", "s2": "api", "s3": "worker"} {
				out = append(out, `{"service":{"id":"`+id+`","name":"`+name+`","slug":"`+name+`","kind":"app"},"config":{},"volumes":[`+volumes[id]+`]}`)
			}
			return http.StatusOK, `{"services":[` + strings.Join(out, ",") + `]}`
		case method == http.MethodGet && strings.HasSuffix(path, "/tcp-proxies"):
			return http.StatusOK, `[]`
		case method == http.MethodGet && volumes[id] != "":
			return http.StatusOK, `[` + volumes[id] + `]`
		case method == http.MethodPost && volumes[id] != "":
			*added = body
			return http.StatusCreated, `{"id":"v1","name":"uploads"}`
		case method == http.MethodDelete:
			return http.StatusOK, `{}`
		}
		return shop(method, path, body)
	})
	return added, sent
}

func TestSharedVolumes(t *testing.T) {
	added, sent := sharedShop(t)
	for _, ref := range []string{"uploads", "v1"} {
		out, err := said(t, "volume", "add", "-s", "api", "--volume", ref, "--mount-path", "/in")
		if err != nil || (*added)["volumeId"] != "v1" || (*added)["mountPath"] != "/in" || !strings.Contains(out, "api now shares web's volume uploads, at /in") {
			t.Errorf("add %s: %v, sent %v\n%s", ref, err, *added, out)
		}
	}
	if _, err := said(t, "volume", "add", "-s", "api", "--mount-path", "/new"); err != nil || len(*added) != 1 {
		t.Errorf("a new one: %v, sent %v", err, *added)
	}
	*sent = nil
	for ref, want := range map[string]string{"nothing": "no volume nothing in production", "cache": "2 volumes are called cache"} {
		if _, err := said(t, "volume", "add", "-s", "worker", "--volume", ref, "--mount-path", "/in"); err == nil || !strings.Contains(err.Error(), want) || len(*sent) != 0 {
			t.Errorf("add %s: %v, sent %v", ref, err, *sent)
		}
	}

	for service, want := range map[string]string{"web": "/srv", "worker": "/data"} {
		if out, err := said(t, "volume", "list", "-s", service); err != nil || !strings.Contains(out, "uploads  "+want) || strings.Count(out, "belongs to web, shared with worker") != 1 {
			t.Errorf("list of %s: %v\n%s", service, err, out)
		}
	}

	if out, err := said(t, "volume", "delete", "uploads", "-s", "worker", "-y"); err != nil || !strings.Contains(out, "Took volume uploads away from worker; it stays with web") || strings.Contains(out, "Deleted") {
		t.Errorf("take away: %v\n%s", err, out)
	}
	if len(*sent) != 1 || (*sent)[0] != "DELETE /services/s3/volumes/v1" {
		t.Errorf("sent %v", *sent)
	}
}

func TestSharedVolumesForAgents(t *testing.T) {
	added, _ := sharedShop(t)
	call := agentCall(t)
	text := func(tool string, args map[string]any) string {
		return call(tool, args).Content[0].(*mcp.TextContent).Text
	}
	if out := text("create-volume", map[string]any{"service": "api", "mountPath": "/in", "volume": "uploads"}); (*added)["volumeId"] != "v1" {
		t.Errorf("sent %v: %s", *added, out)
	}
	if out := text("delete-volume", map[string]any{"service": "worker", "volume": "v1"}); !strings.Contains(out, "taken away from worker") || strings.Contains(out, "canBePutBack") {
		t.Errorf("take away: %s", out)
	}
}

// A file cannot say that two services share a volume: it says that instead, and does not list it as the
// worker's own, which would make an empty one elsewhere.
func TestConfigPullSaysWhatIsShared(t *testing.T) {
	sharedShop(t)
	stderr := onStderr(t)
	for _, format := range []string{"json", "ts"} {
		out, err := said(t, "config", "pull", "-f", "-", "--format", format)
		if err != nil || !strings.Contains(out, "/srv") || strings.Contains(out, `["/data"]`) || strings.Contains(out, `"/data"`) {
			t.Errorf("%s: %v\n%s", format, err, out)
		}
		if strings.Contains(out, "// worker also uses web's volume uploads, at /data") != (format == "ts") {
			t.Errorf("%s: the comment\n%s", format, out)
		}
	}
	if told := stderr(); strings.Count(told, "servera volume add -s worker --volume uploads --mount-path /data") != 2 {
		t.Errorf("said %s", told)
	}
}

// onStderr keeps what is said on stderr from now on, until it is asked for.
func onStderr(t *testing.T) func() string {
	t.Helper()
	was := os.Stderr
	f, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = f
	t.Cleanup(func() { os.Stderr = was; f.Close() })
	return func() string {
		os.Stderr = was
		raw, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
}
