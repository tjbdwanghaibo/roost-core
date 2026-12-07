package roost

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These are tiny module-graph fixtures, not framework releases. The proxy
// speaks the real Go protocol; no installed roost module, network, VCS,
// replace, or ambient workspace can answer the selection on its behalf.
func TestSelectedCoreFloorWithLaggingFileProxy(t *testing.T) {
	const old = "v1.25.0"
	floor := minimumVersions.Core
	major, minor, patch, _ := releaseVersion(floor)
	high := fmt.Sprintf("v%d.%d.%d", major, minor, patch+1)
	for _, tc := range []struct{ name, initial, listed, want string }{
		{"lagging", old, old, ""}, {"update", old, old + "\n" + floor, floor}, {"keepHigher", high, old + "\n" + floor, high},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxy := t.TempDir()
			dir := filepath.Join(proxy, filepath.FromSlash(coreModulePath), "@v")
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			for _, version := range []string{old, floor, high} {
				// Only the explicitly locked higher release is addressable on
				// the lagging list; the too-old case cannot download the floor.
				if version != tc.initial && !strings.Contains(tc.listed, version) {
					continue
				}
				writeCoreFixtureVersion(t, dir, version)
			}
			writeProjectFile(t, dir, "list", tc.listed+"\n")
			p := filepath.ToSlash(proxy)
			if !strings.HasPrefix(p, "/") {
				p = "/" + p
			}
			t.Setenv("GOPROXY", (&url.URL{Scheme: "file", Path: p}).String())
			t.Setenv("GOSUMDB", "off")
			t.Setenv("GONOPROXY", "none")
			t.Setenv("GOMODCACHE", t.TempDir())
			t.Setenv("GOFLAGS", strings.TrimSpace(os.Getenv("GOFLAGS")+" -modcacherw"))
			t.Setenv("GOTOOLCHAIN", "local")
			root := t.TempDir()
			m := DefaultManifest("planet", "example.com/planet", nil, nil, nil)
			raw, err := m.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			writeProjectFile(t, root, ManifestName, string(raw))
			writeProjectFile(t, root, "go.mod", fmt.Sprintf("module example.com/planet\n\ngo 1.27.0\n\nrequire %s %s\n", coreModulePath, tc.initial))
			writeProjectFile(t, root, "app.go", `package planet; import _ "`+coreModulePath+`"`)
			before := snapshotTree(t, root)
			var output bytes.Buffer
			err = UpdateFrameworkDependencies(context.Background(), root, m, &output, &output)
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "Go selected "+coreModulePath+"@"+old) || !strings.Contains(err.Error(), floor) {
					t.Fatalf("%v\n%s", err, &output)
				}
				assertTreeUnchanged(t, "lagging proxy", before, snapshotTree(t, root))
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, &output)
			}
			var selected bytes.Buffer
			if err := runDependencyCommand(context.Background(), root, &selected, &output, "list", "-mod=readonly", "-m", "-f", "{{if .Replace}}replaced{{else}}{{.Version}}{{end}}", coreModulePath); err != nil {
				t.Fatalf("%v\n%s", err, &output)
			}
			if got := strings.TrimSpace(selected.String()); got != tc.want {
				t.Fatalf("selected %s, want %s", got, tc.want)
			}
		})
	}
}

func writeCoreFixtureVersion(t *testing.T, dir, version string) {
	t.Helper()
	mod := "module " + coreModulePath + "\n\ngo 1.27.0\n"
	writeProjectFile(t, dir, version+".mod", mod)
	writeProjectFile(t, dir, version+".info", `{"Version":"`+version+`","Time":"2020-01-01T00:00:00Z"}`)
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, file := range []struct{ name, body string }{{"go.mod", mod}, {"fixture.go", "package fixture\n"}} {
		dst, err := w.Create(coreModulePath + "@" + version + "/" + file.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(dst, file.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, version+".zip"), buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestSelectedCoreReplacementCannotHideOldVersion(t *testing.T) {
	const old = "v1.25.0"
	for _, tc := range []struct {
		name, locked, replacement string
		reject                    bool
	}{
		{"lowLockWithLocalSource", old, "", true}, {"oldReplacement", minimumVersions.Core, old, true}, {"localSource", minimumVersions.Core, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var notice bytes.Buffer
			run := func(_ context.Context, _ string, out, _ io.Writer, args ...string) error {
				if args[0] == "list" {
					_, err := fmt.Fprintf(out, `{"Path":%q,"Version":%q,"Replace":{"Path":"../source","Version":%q}}`, coreModulePath, tc.locked, tc.replacement)
					return err
				}
				return nil
			}
			err := tidyAndCheckCore(context.Background(), t.TempDir(), &notice, io.Discard, run)
			if tc.reject {
				if err == nil || !strings.Contains(err.Error(), old) {
					t.Fatalf("expected rejection of %s, got %v", old, err)
				}
			} else if err != nil || !strings.Contains(notice.String(), "published core compatibility not verified") {
				t.Fatalf("%v: %s", err, &notice)
			}
		})
	}
}

// Exercise the real CLI boundary: if get/tidy succeed yet the selected graph is
// below the floor, staged generated files and dependency files must not leak.
func TestSelectedCoreRejectionAtProjectCommit(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("POSIX command double")
	}
	root := copyOfNewProject(t, "configdata")
	bin := t.TempDir()
	const old = "v1.25.0"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\ncase \"$1\" in list) echo '{\"Path\":\""+coreModulePath+"\",\"Version\":\""+old+"\"}';; esac\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	target := filepath.Join(t.TempDir(), "planet")
	for _, args := range [][]string{{"project", "new", "planet", "-module", "example.com/planet", "-mods", "configdata", "-out", target}, {"project", "upgrade", "--root", root, "-core", minimumVersions.Core}, {"generate", "--root", root}} {
		before := snapshotTree(t, root)
		err := Run(args, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "Go selected "+coreModulePath+"@"+old) {
			t.Fatalf("%v: %v", args, err)
		}
		if _, err = os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("new published target: %v", err)
		}
		assertTreeUnchanged(t, strings.Join(args, " "), before, snapshotTree(t, root))
	}
}
