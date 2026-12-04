package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestComparableReleaseVersion(t *testing.T) {
	tests := []struct {
		value string
		want  bool
	}{
		{value: "v1.2.3", want: true},
		{value: "1.2.3", want: true},
		{value: "v1.2.3-beta", want: true},
		{value: "20261201-beta", want: false},
		{value: "devel", want: false},
		{value: "1.2", want: false},
	}
	for _, test := range tests {
		_, got := comparableReleaseVersion(test.value)
		if got != test.want {
			t.Errorf("comparableReleaseVersion(%q) valid = %t, want %t", test.value, got, test.want)
		}
	}
}

func TestPendingServerUpdatePreservesPreviousBinaryAndWritesAttemptMarkers(t *testing.T) {
	previousVersion := Version
	Version = "v1.2.3"
	t.Cleanup(func() { Version = previousVersion })
	root := projectTempDir(t)
	dataDir := filepath.Join(root, "data")
	executable := filepath.Join(root, "timezones")
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, []byte("previous executable"), 0700); err != nil {
		t.Fatal(err)
	}
	pending, err := preparePendingServerUpdate(executable, "v1.2.4", dataDir)
	if err != nil {
		t.Fatalf("prepare pending update: %v", err)
	}
	if pending.PreviousVersion != "v1.2.3" || pending.AttemptedVersion != "v1.2.4" || pending.InstallPath != executable {
		t.Fatalf("unexpected pending update: %+v", pending)
	}
	previous, err := os.ReadFile(executable + ".previous")
	if err != nil || string(previous) != "previous executable" {
		t.Fatalf("previous executable = %q, %v", previous, err)
	}
	record, err := readPendingServerUpdate(executable)
	if err != nil || record == nil || record.AttemptedVersion != "v1.2.4" {
		t.Fatalf("pending record = %+v, %v", record, err)
	}
	marker := filepath.Join(dataDir, "update", "v1.2.4.attempt")
	if matches, err := readMatchingUpdateMarker(marker, "v1.2.4"); err != nil || !matches {
		t.Fatalf("attempt marker valid = %t, %v", matches, err)
	}
	if err := cancelPendingServerUpdate(pending); err != nil {
		t.Fatalf("cancel pending update: %v", err)
	}
}

func TestRecoverPendingServerUpdateRollsBackAndLeavesNotice(t *testing.T) {
	previousVersion := Version
	Version = "v1.2.3"
	t.Cleanup(func() { Version = previousVersion })
	root := projectTempDir(t)
	dataDir := filepath.Join(root, "data")
	executable := filepath.Join(root, "timezones")
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, []byte("candidate executable"), 0700); err != nil {
		t.Fatal(err)
	}
	pending := &pendingServerUpdate{PreviousVersion: "v1.2.3", AttemptedVersion: "v1.2.4", InstallPath: executable}
	encoded, err := json.Marshal(pending)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable+".update-pending.json", encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable+".previous", []byte("previous executable"), 0700); err != nil {
		t.Fatal(err)
	}
	updateDir := filepath.Join(dataDir, "update")
	if err := os.MkdirAll(updateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(updateDir, "v1.2.4.attempt.consumed"), []byte("v1.2.4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := recoverPendingServerUpdateAt(executable, dataDir); err == nil || !strings.Contains(err.Error(), "restart to run the restored executable") {
		t.Fatalf("recover pending update error = %v, want restart request", err)
	}
	contents, err := os.ReadFile(executable)
	if err != nil || string(contents) != "previous executable" {
		t.Fatalf("restored executable = %q, %v", contents, err)
	}
	if _, err := os.Stat(executable + ".update-pending.json"); !os.IsNotExist(err) {
		t.Fatalf("pending record remains after rollback: %v", err)
	}
	notice, noticePath, err := readUpdateRollbackNotice(dataDir)
	if err != nil || notice == nil || notice.AttemptedVersion != "v1.2.4" || noticePath == "" {
		t.Fatalf("rollback notice = %+v, %q, %v", notice, noticePath, err)
	}
	if err := completeUpdateRollbackNotice(noticePath); err != nil {
		t.Fatalf("remove delivered rollback notice: %v", err)
	}
}

func TestPendingServerUpdateReadinessFinalizesCandidate(t *testing.T) {
	root := projectTempDir(t)
	dataDir := filepath.Join(root, "data")
	executable := filepath.Join(root, "timezones")
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, []byte("candidate executable"), 0700); err != nil {
		t.Fatal(err)
	}
	pending := &pendingServerUpdate{PreviousVersion: "v1.2.3", AttemptedVersion: "v1.2.4", InstallPath: executable}
	encoded, err := json.Marshal(pending)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable+".update-pending.json", encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable+".previous", []byte("previous executable"), 0700); err != nil {
		t.Fatal(err)
	}
	updateDir := filepath.Join(dataDir, "update")
	if err := os.MkdirAll(updateDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(updateDir, "v1.2.4.ready"), []byte("v1.2.4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := recoverPendingServerUpdateAt(executable, dataDir); err != nil {
		t.Fatalf("finalize ready update: %v", err)
	}
	for _, path := range []string{executable + ".update-pending.json", executable + ".previous"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("finalized update file %s remains: %v", filepath.Base(path), err)
		}
	}
}

func TestServerRestartArgumentsRemoveUpdateCommands(t *testing.T) {
	got := serverRestartArguments([]string{"--data", "/tmp/data", "--update", "yes", "--port", "8080"})
	want := []string{"--data", "/tmp/data", "--port", "8080"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("server restart args = %#v, want %#v", got, want)
	}
	got = serverRestartArguments([]string{"--maintenance", "update", "yes", "--config", "/tmp/config"})
	want = []string{"--config", "/tmp/config"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("maintenance restart args = %#v, want %#v", got, want)
	}
}

func TestUpdateAttemptMarkerCanBeConsumedOnlyOnce(t *testing.T) {
	root := projectTempDir(t)
	dataDir := filepath.Join(root, "data")
	updateDir := filepath.Join(dataDir, "update")
	if err := os.MkdirAll(updateDir, 0700); err != nil {
		t.Fatal(err)
	}
	version := "v1.2.4"
	marker := filepath.Join(updateDir, version+".attempt")
	if err := os.WriteFile(marker, []byte(version+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	pending := &pendingServerUpdate{AttemptedVersion: version}
	t.Setenv(updateAttemptEnvironmentName(), version)
	if !updateAttemptMatches(pending, updateDir) {
		t.Fatal("matching update-attempt marker was not accepted")
	}
	if _, err := os.Stat(filepath.Join(updateDir, version+".attempt.consumed")); err != nil {
		t.Fatalf("consumed attempt marker is missing: %v", err)
	}
	if err := os.Unsetenv(updateAttemptEnvironmentName()); err != nil {
		t.Fatal(err)
	}
	if updateAttemptMatches(pending, updateDir) {
		t.Fatal("consumed update-attempt marker was replayed")
	}
}

func TestMatchesUpdateBranch(t *testing.T) {
	tests := []struct {
		branch  string
		tag     string
		preview bool
		want    bool
	}{
		{branch: "stable", tag: "v1.2.3", want: true},
		{branch: "beta", tag: "v1.2.3", want: true},
		{branch: "devel", tag: "v1.2.3", want: true},
		{branch: "stable", tag: "v1.2.4-beta", preview: true, want: false},
		{branch: "beta", tag: "v1.2.4-beta", preview: true, want: true},
		{branch: "devel", tag: "devel", preview: true, want: true},
	}
	for _, test := range tests {
		got := matchesUpdateBranch(githubRelease{TagName: test.tag, Prerelease: test.preview}, test.branch)
		if got != test.want {
			t.Errorf("matchesUpdateBranch(%q, %q) = %t, want %t", test.branch, test.tag, got, test.want)
		}
	}
}

func TestUpdateBranchConfigurationLifecycle(t *testing.T) {
	configDir := projectTempDir(t)
	t.Setenv("CONFIG_DIR", configDir)
	branch, gotDir, err := currentUpdateBranch()
	if err != nil || branch != "stable" || gotDir != configDir {
		t.Fatalf("default update branch = %q, %q, %v", branch, gotDir, err)
	}
	maintenancePath := filepath.Join(configDir, "server.d", "maintenance.yml")
	if err := os.MkdirAll(filepath.Dir(maintenancePath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(maintenancePath, []byte("server:\n  port: '8080'\n  update:\n    branch: stable\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveUpdateBranch(configDir, "beta"); err != nil {
		t.Fatalf("save update branch: %v", err)
	}
	branch, _, err = currentUpdateBranch()
	if err != nil || branch != "beta" {
		t.Fatalf("saved update branch = %q, %v", branch, err)
	}
	content, err := os.ReadFile(maintenancePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "port: '8080'") && !strings.Contains(string(content), "port: \"8080\"") || !strings.Contains(string(content), "branch: beta") {
		t.Fatalf("saved source drop-in lost existing settings or branch: %s", content)
	}
	if err := os.WriteFile(maintenancePath, []byte("server: ["), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := currentUpdateBranch(); err == nil {
		t.Fatal("currentUpdateBranch accepted malformed YAML")
	}
	if err := saveUpdateBranch(configDir, "devel"); err == nil {
		t.Fatal("saveUpdateBranch accepted malformed YAML")
	}
	if err := os.WriteFile(maintenancePath, []byte("server: scalar\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := saveUpdateBranch(configDir, "devel"); err == nil {
		t.Fatal("saveUpdateBranch accepted a non-mapping server value")
	}
}

func TestRunUpdateCommandBranchAndUsage(t *testing.T) {
	configDir := projectTempDir(t)
	t.Setenv("CONFIG_DIR", configDir)
	if err := runUpdateCommand("branch", []string{"development"}); err != nil {
		t.Fatalf("set development update channel: %v", err)
	}
	branch, _, err := currentUpdateBranch()
	if err != nil || branch != "devel" {
		t.Fatalf("update branch = %q, %v", branch, err)
	}
	for _, test := range []struct {
		command string
		args    []string
	}{
		{command: "branch"},
		{command: "branch", args: []string{"unknown"}},
		{command: "check", args: []string{"unexpected"}},
		{command: "unknown"},
	} {
		if err := runUpdateCommand(test.command, test.args); err == nil {
			t.Errorf("runUpdateCommand(%q, %#v) unexpectedly succeeded", test.command, test.args)
		}
	}
}

func TestReleaseAgeAndVersionComparison(t *testing.T) {
	previousEpoch := BuildEpoch
	previousVersion := Version
	t.Cleanup(func() {
		BuildEpoch = previousEpoch
		Version = previousVersion
	})
	BuildEpoch = "1735689600"
	if got := buildTime(); !got.Equal(time.Unix(1735689600, 0).UTC()) {
		t.Fatalf("buildTime() = %s", got)
	}
	BuildEpoch = "invalid"
	if !buildTime().IsZero() {
		t.Fatal("buildTime() should be zero for an invalid epoch")
	}
	Version = "v1.2.3"
	newRelease := githubRelease{TagName: "v1.2.4"}
	oldRelease := githubRelease{TagName: "v1.2.2"}
	if !isNewerRelease(newRelease, "stable") || isNewerRelease(oldRelease, "stable") {
		t.Fatal("stable version comparison returned an incorrect result")
	}
	Version = "devel"
	BuildEpoch = "1735689600"
	if !isNewerRelease(githubRelease{TagName: "devel", PublishedAt: time.Unix(1735689601, 0)}, "devel") {
		t.Fatal("newer development release was rejected")
	}
	if isNewerRelease(githubRelease{TagName: "devel", PublishedAt: time.Unix(1735689600, 0)}, "devel") {
		t.Fatal("development release at the current build epoch was accepted")
	}
}

func TestFindUpdateUsesReleaseChannelAndValidatesResponses(t *testing.T) {
	previousVersion, previousEpoch := Version, BuildEpoch
	Version, BuildEpoch = "v1.2.3", "1735689600"
	t.Cleanup(func() {
		Version, BuildEpoch = previousVersion, previousEpoch
	})
	tests := []struct {
		name     string
		branch   string
		status   int
		body     string
		wantTag  string
		wantErr  bool
		wantPath string
	}{
		{name: "stable update", branch: "stable", status: http.StatusOK, body: `{"tag_name":"v1.2.4","published_at":"2026-01-01T00:00:00Z"}`, wantTag: "v1.2.4", wantPath: "/repos/apimgr/timezones/releases/latest"},
		{name: "stable current", branch: "stable", status: http.StatusOK, body: `{"tag_name":"v1.2.3","published_at":"2026-01-01T00:00:00Z"}`, wantPath: "/repos/apimgr/timezones/releases/latest"},
		{name: "not found", branch: "stable", status: http.StatusNotFound, body: `{}`, wantPath: "/repos/apimgr/timezones/releases/latest"},
		{name: "service error", branch: "stable", status: http.StatusBadGateway, body: `failure`, wantErr: true, wantPath: "/repos/apimgr/timezones/releases/latest"},
		{name: "malformed stable response", branch: "stable", status: http.StatusOK, body: `{`, wantErr: true, wantPath: "/repos/apimgr/timezones/releases/latest"},
		{name: "beta channel", branch: "beta", status: http.StatusOK, body: `[{"tag_name":"v1.2.4-beta","prerelease":true,"published_at":"2026-01-01T00:00:00Z"},{"tag_name":"v1.2.4","published_at":"2026-01-01T00:00:00Z"}]`, wantTag: "v1.2.4-beta", wantPath: "/repos/apimgr/timezones/releases"},
		{name: "development channel", branch: "devel", status: http.StatusOK, body: `[{"tag_name":"devel","prerelease":true,"published_at":"2026-01-01T00:00:00Z"}]`, wantTag: "devel", wantPath: "/repos/apimgr/timezones/releases"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
				if request.URL.Path != test.wantPath {
					t.Errorf("release request path = %q, want %q", request.URL.Path, test.wantPath)
				}
				if request.Header.Get("Accept") != "application/vnd.github+json" {
					t.Errorf("release request Accept = %q", request.Header.Get("Accept"))
				}
				return &http.Response{
					StatusCode: test.status,
					Status:     http.StatusText(test.status),
					Body:       io.NopCloser(strings.NewReader(test.body)),
					Header:     make(http.Header),
					Request:    request,
				}, nil
			})}
			release, err := findUpdateWithClient(context.Background(), test.branch, client)
			if (err != nil) != test.wantErr {
				t.Fatalf("findUpdateWithClient error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && (release == nil) != (test.wantTag == "") {
				t.Fatalf("findUpdateWithClient release = %#v, want tag %q", release, test.wantTag)
			}
			if release != nil && release.TagName != test.wantTag {
				t.Fatalf("release tag = %q, want %q", release.TagName, test.wantTag)
			}
		})
	}
}
