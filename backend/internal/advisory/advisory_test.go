package advisory

import (
	"strings"
	"testing"

	"aduana/backend/internal/render"
)

func size(b int64) *int64 { return &b }

func TestShell(t *testing.T) {
	for _, c := range []struct {
		name string
		img  Image
		want Status
	}{
		{"not scanned", Image{NotScanned: "Image scanning is off."}, Unknown},
		{"distroless", Image{Scanned: true, OSPackages: []string{"base-files", "tzdata"}}, Pass},
		{"no OS", Image{Scanned: true, OSPackages: []string{}}, Pass},
		{"debian slim", Image{Scanned: true, OSPackages: []string{"bash", "coreutils", "dash"}}, Fail},
		{"alpine", Image{Scanned: true, OSPackages: []string{"busybox", "musl"}}, Fail},
	} {
		got := Shell(c.img)
		if got.Status != c.want {
			t.Errorf("%s: status %s, want %s", c.name, got.Status, c.want)
		}
		if got.Status == Fail && got.Severity != High {
			t.Errorf("%s: severity %s", c.name, got.Severity)
		}
		if got.Status == Unknown && got.Summary != c.img.NotScanned {
			t.Errorf("%s: summary %q", c.name, got.Summary)
		}
	}
	if got := Shell(Image{Scanned: true, OSPackages: []string{"bash", "dash"}}); got.Evidence["packages"].([]string)[1] != "dash" {
		t.Errorf("evidence %v", got.Evidence)
	}
}

func TestSudo(t *testing.T) {
	withSudo := Image{Scanned: true, OSPackages: []string{"bash", "sudo"}}
	for _, c := range []struct {
		name     string
		img      Image
		sec      render.SecuritySpec
		status   Status
		severity string
	}{
		{"none", Image{Scanned: true, OSPackages: []string{"bash"}}, render.SecuritySpec{}, Pass, ""},
		{"blocked by defaults", withSudo, render.SecuritySpec{}, Fail, Medium},
		{"escalation allowed", withSudo, render.SecuritySpec{AllowPrivilegeEscalation: true}, Fail, Critical},
		{"root", withSudo, render.SecuritySpec{RunAsRoot: true}, Fail, Critical},
		{"privileged", Image{Scanned: true, OSPackages: []string{"doas"}}, render.SecuritySpec{Privileged: true}, Fail, Critical},
		{"not scanned", Image{NotScanned: "x"}, render.SecuritySpec{}, Unknown, ""},
	} {
		got := Sudo(c.img, c.sec)
		if got.Status != c.status || got.Severity != c.severity {
			t.Errorf("%s: %s/%s, want %s/%s", c.name, got.Status, got.Severity, c.status, c.severity)
		}
	}
}

func TestSize(t *testing.T) {
	for _, c := range []struct {
		name     string
		img      Image
		status   Status
		severity string
	}{
		{"waiting", Image{}, Unknown, ""},
		{"registry refused", Image{SizeFailed: true}, Unknown, ""},
		{"small", Image{SizeBytes: size(20 * mib)}, Pass, ""},
		{"at the limit", Image{SizeBytes: size(100 * mib)}, Pass, ""},
		{"a bit large", Image{SizeBytes: size(180 * mib)}, Fail, Low},
		{"large", Image{SizeBytes: size(300 * mib)}, Fail, Medium},
		{"huge", Image{SizeBytes: size(2 << 30)}, Fail, High},
	} {
		got := Size(c.img)
		if got.Status != c.status || got.Severity != c.severity {
			t.Errorf("%s: %s/%s, want %s/%s", c.name, got.Status, got.Severity, c.status, c.severity)
		}
	}
	got := Size(Image{SizeBytes: size(300 * mib), OS: "debian 12.8", Layers: 7})
	if got.Summary != "The image is 300 MiB to download, in 7 layers. Under 100 MiB is a good target." {
		t.Errorf("summary %q", got.Summary)
	}
	if want := "based on debian 12.8"; !strings.Contains(got.Detail, want) {
		t.Errorf("detail doesn't suggest a slimmer base: %q", got.Detail)
	}
	if got := Size(Image{SizeBytes: size(300 * mib), OS: "alpine 3.20.1"}); strings.Contains(got.Detail, "based on") {
		t.Errorf("suggested a slimmer base for alpine: %q", got.Detail)
	}
}

func TestLogs(t *testing.T) {
	for _, c := range []struct {
		name     string
		stats    LogStats
		status   Status
		severity string
		summary  string
	}{
		{"off", LogStats{Unavailable: "Log collection is off."}, Unknown, "", "Log collection is off."},
		{"quiet", LogStats{}, Unknown, "", "The app wrote no logs in the last 24 hours."},
		{"plain text", LogStats{Lines: 100, JSON: 10, JSONLevel: 10}, Fail, Medium, "10% of the app's recent log lines are JSON."},
		{"no levels", LogStats{Lines: 100, JSON: 95, JSONLevel: 20}, Fail, Low, "The app logs JSON, but only 21% of those lines have a level."},
		{"good", LogStats{Lines: 100, JSON: 90, JSONLevel: 90}, Pass, "", "90% of the app's recent log lines are JSON with a level."},
		{"almost all", LogStats{Lines: 1000, JSON: 999, JSONLevel: 999}, Pass, "", "99% of the app's recent log lines are JSON with a level."},
	} {
		got := Logs(c.stats)
		if got.Status != c.status || got.Severity != c.severity || got.Summary != c.summary {
			t.Errorf("%s: %s/%s %q", c.name, got.Status, got.Severity, got.Summary)
		}
	}
}

func TestCheckRunsEveryCheck(t *testing.T) {
	got := Check(Image{}, render.SecuritySpec{}, LogStats{})
	ids := []string{}
	for _, a := range got {
		ids = append(ids, a.ID)
	}
	want := []string{"no-shell", "no-sudo", "image-size", "json-logs"}
	if len(ids) != len(want) {
		t.Fatalf("ids %v", ids)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("ids %v, want %v", ids, want)
		}
	}
}

func TestAdviceForImagesWithoutADockerfile(t *testing.T) {
	big := int64(sizeHigh + 1)
	img := Image{Scanned: true, OS: "ubuntu 24.04", OSPackages: []string{"bash"}, SizeBytes: &big, Buildpacks: true}
	for _, a := range Check(img, render.SecuritySpec{}, LogStats{Unavailable: "off"}) {
		if a.ID == "no-shell" {
			t.Error("asks to take the shell out of a base image nobody chose")
		}
		for _, s := range a.Snippets {
			if s.Language == "dockerfile" {
				t.Errorf("%s: shows a Dockerfile", a.ID)
			}
		}
		if a.ID == "image-size" && (a.Status != Fail || strings.Contains(a.Detail, "two stages")) {
			t.Errorf("size: %+v", a)
		}
	}
}
