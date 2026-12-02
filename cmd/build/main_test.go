package main

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestWindowsManifestVersion(t *testing.T) {
	icon, err := os.ReadFile(filepath.Join("..", "..", "assets", "kobashi-icon.ico"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ version, want string }{
		{"1", "1.0.0.0"},
		{"1.0", "1.0.0.0"},
		{"2.1.7", "2.1.7.0"},
		{"1.2.3.4", "1.2.3.4"},
		{"65535.0.65535.0", "65535.0.65535.0"},
	} {
		t.Run(tt.version, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "resources.syso")
			if err := writeWindowsResources(path, icon, tt.version); err != nil {
				t.Fatal(err)
			}
			file, err := pe.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			section := file.Section(".rsrc")
			if section == nil {
				t.Fatal("missing resource section")
			}
			data, err := section.Data()
			if err != nil {
				t.Fatal(err)
			}
			read32 := func(offset uint32) uint32 {
				return binary.LittleEndian.Uint32(data[offset:])
			}
			count := int(binary.LittleEndian.Uint16(data[14:]))
			for i := 0; i < count; i++ {
				entry := uint32(16 + i*8)
				if read32(entry) != 24 {
					continue
				}
				directory := read32(entry+4) & 0x7fffffff
				directory = read32(directory+20) & 0x7fffffff
				resource := read32(directory + 20)
				offset, size := read32(resource), read32(resource+4)
				var manifest struct {
					Identity struct {
						Version string `xml:"version,attr"`
						Name    string `xml:"name,attr"`
					} `xml:"assemblyIdentity"`
				}
				if err := xml.Unmarshal(data[offset:offset+size], &manifest); err != nil {
					t.Fatal(err)
				}
				if manifest.Identity.Version != tt.want {
					t.Fatalf("assembly version = %q, want %q", manifest.Identity.Version, tt.want)
				}
				if manifest.Identity.Name != "com.pomegram.kobashi" {
					t.Fatal("application manifest retained the legacy product identity")
				}
				return
			}
			t.Fatal("missing application manifest")
		})
	}
}

func TestWindowsResourcesRejectInvalidVersion(t *testing.T) {
	icon, err := os.ReadFile(filepath.Join("..", "..", "assets", "kobashi-icon.ico"))
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"", "1..0", "-1.0", "1.0-beta", "65536.0", "1.2.3.4.5"} {
		t.Run(version, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "resources.syso")
			if err := writeWindowsResources(path, icon, version); err == nil {
				t.Fatal("invalid Windows version accepted")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("resource output created for invalid version", err)
			}
		})
	}
}

func TestWindowsVersionResourceUsesAppName(t *testing.T) {
	encoded := func(value string) []byte {
		units := utf16.Encode([]rune(value + "\x00"))
		data := make([]byte, len(units)*2)
		for i, unit := range units {
			put16(data, i*2, unit)
		}
		return data
	}
	data := versionResource("2.1.7")
	for _, value := range []string{"Kobashi", "Kobashi.exe", "2.1.7"} {
		if !bytes.Contains(data, encoded(value)) {
			t.Fatal("missing Windows product metadata", value)
		}
	}
	for _, value := range []string{"ModelBridge", "ModelBridge.exe", "Kobashi2", "Kobashi2.exe"} {
		if bytes.Contains(data, encoded(value)) {
			t.Fatal("old Windows product metadata retained", value)
		}
	}
}

func TestBuildRejectsCheckoutAndCloudScratch(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.MkdirAll(source, 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(source, "scratch"), filepath.Join(root, "OneDrive - Test", "scratch"), filepath.Join(root, "Library", "CloudStorage", "provider", "scratch")} {
		if _, err := localPath(path, source); err == nil {
			t.Fatal("unsafe scratch accepted", path)
		}
	}
	if _, err := localPath(filepath.Join(root, "local", "scratch"), source); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OneDriveCommercial", filepath.Join(root, "custom-cloud"))
	if _, err := localPath(filepath.Join(root, "custom-cloud", "scratch"), source); err == nil {
		t.Fatal("cloud override accepted")
	}
}
func TestPublishOnlyFinishedArtifactsWithChecksums(t *testing.T) {
	source := t.TempDir()
	scratch := t.TempDir()
	dist := filepath.Join(source, "dist")
	if err := os.MkdirAll(dist, 0700); err != nil {
		t.Fatal(err)
	}
	writeReleaseFixture(t, dist, map[string]string{
		"Kobashi.exe":                     "old exe",
		"Kobashi.app/Contents/Info.plist": "old plist",
	})
	built := filepath.Join(scratch, "Kobashi.exe")
	if err := os.WriteFile(built, []byte("native"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := publish(dist, built, "Kobashi.exe"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dist, "Kobashi.app", "Contents", "Info.plist"))
	if err != nil || string(data) != "old plist" {
		t.Fatal("other platform overwritten", err)
	}
	sums, err := os.ReadFile(filepath.Join(dist, "SHA256SUMS.txt"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(sums)), "\n")
	if len(lines) != 2 {
		t.Fatal("missing release checksums", string(sums))
	}
	for _, line := range lines {
		parts := strings.Fields(line)
		if len(parts) != 2 {
			t.Fatal(line)
		}
		digest, err := checksum(filepath.Join(dist, parts[1]))
		if err != nil || digest != parts[0] {
			t.Fatal("invalid checksum", line, err)
		}
	}
	files, _ := os.ReadDir(dist)
	if len(files) != 3 {
		t.Fatal("intermediates were published", files)
	}
}

func writeReleaseFixture(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPublishCreatesAppBundle(t *testing.T) {
	scratch := t.TempDir()
	writeReleaseFixture(t, scratch, map[string]string{
		"Kobashi.app/Contents/Info.plist": "plist",
	})
	dist := filepath.Join(t.TempDir(), "release with spaces")
	if err := publish(dist, filepath.Join(scratch, "Kobashi.app"), "Kobashi.app"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dist, "Kobashi.app", "Contents", "Info.plist"))
	if err != nil || string(data) != "plist" {
		t.Fatal("bundle not published", err)
	}
	files, err := os.ReadDir(dist)
	if err != nil || len(files) != 2 {
		t.Fatal("unexpected release files", files, err)
	}
}

func TestPublishAppReplacesBundleAndPreservesWindowsRelease(t *testing.T) {
	dist := t.TempDir()
	scratch := t.TempDir()
	writeReleaseFixture(t, dist, map[string]string{
		"Kobashi.exe":                       "windows",
		"Kobashi.app/Contents/Info.plist":   "old plist",
		"Kobashi.app/Contents/obsolete.txt": "obsolete",
	})
	bundle := map[string]string{
		"Kobashi.app/Contents/Info.plist":                      "plist",
		"Kobashi.app/Contents/MacOS/Kobashi":               "cocoa",
		"Kobashi.app/Contents/Resources/AppIcon.icns":          "icon",
		"Kobashi.app/Contents/Resources/bin/kobashi-arm64": "arm64",
		"Kobashi.app/Contents/Resources/bin/kobashi-x64":   "x64",
	}
	writeReleaseFixture(t, scratch, bundle)
	built := filepath.Join(scratch, "Kobashi.app")
	if err := publish(dist, built, "Kobashi.app"); err != nil {
		t.Fatal(err)
	}
	for name, content := range bundle {
		path := filepath.FromSlash(name)
		data, err := os.ReadFile(filepath.Join(dist, path))
		if err != nil || string(data) != content {
			t.Fatal("bundle content mismatch", name, err)
		}
		sourceInfo, err := os.Stat(filepath.Join(scratch, path))
		if err != nil {
			t.Fatal(err)
		}
		publishedInfo, err := os.Stat(filepath.Join(dist, path))
		if err != nil || publishedInfo.Mode().Perm() != sourceInfo.Mode().Perm() {
			t.Fatal("bundle permissions changed", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dist, "Kobashi.app", "Contents", "obsolete.txt")); !os.IsNotExist(err) {
		t.Fatal("obsolete bundle file retained", err)
	}
	data, err := os.ReadFile(filepath.Join(dist, "Kobashi.exe"))
	if err != nil || string(data) != "windows" {
		t.Fatal("Windows release overwritten", err)
	}
	sums, err := os.ReadFile(filepath.Join(dist, "SHA256SUMS.txt"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(sums)), "\n")
	if len(lines) != len(bundle)+1 {
		t.Fatal("missing release checksums", string(sums))
	}
	for _, line := range lines {
		parts := strings.Fields(line)
		if len(parts) != 2 || strings.Contains(parts[1], `\`) {
			t.Fatal("invalid checksum entry", line)
		}
		digest, err := checksum(filepath.Join(dist, filepath.FromSlash(parts[1])))
		if err != nil || digest != parts[0] {
			t.Fatal("invalid checksum", line, err)
		}
	}
	files, err := os.ReadDir(dist)
	if err != nil || len(files) != 3 {
		t.Fatal("intermediates were published", files, err)
	}
}

func TestReplaceArtifactRestoresPreviousBundleOnFailure(t *testing.T) {
	dist := t.TempDir()
	writeReleaseFixture(t, dist, map[string]string{
		"Kobashi.app/Contents/Info.plist": "previous",
	})
	target := filepath.Join(dist, "Kobashi.app")
	if err := replaceArtifact(filepath.Join(dist, "missing.app"), target, func() error {
		t.Fatal("commit called after artifact replacement failed")
		return nil
	}); err == nil {
		t.Fatal("missing bundle accepted")
	}
	data, err := os.ReadFile(filepath.Join(target, "Contents", "Info.plist"))
	if err != nil || string(data) != "previous" {
		t.Fatal("previous bundle not restored", err)
	}
	files, err := os.ReadDir(dist)
	if err != nil || len(files) != 1 {
		t.Fatal("backup directory retained after rollback", files, err)
	}
}

func TestReplaceArtifactRestoresPreviousReleaseWhenCommitFails(t *testing.T) {
	dist := t.TempDir()
	source := filepath.Join(t.TempDir(), "new.exe")
	target := filepath.Join(dist, "Kobashi.exe")
	writeReleaseFixture(t, dist, map[string]string{
		"Kobashi.exe": "previous",
		"SHA256SUMS.txt":  "previous checksums",
	})
	if err := os.WriteFile(source, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	commitErr := errors.New("manifest replacement failed")
	err := replaceArtifact(source, target, func() error { return commitErr })
	if !errors.Is(err, commitErr) {
		t.Fatal("commit failure not preserved", err)
	}
	for name, want := range map[string]string{
		"Kobashi.exe": "previous",
		"SHA256SUMS.txt":  "previous checksums",
	} {
		data, err := os.ReadFile(filepath.Join(dist, name))
		if err != nil || string(data) != want {
			t.Fatal("previous release changed", name, err)
		}
	}
	data, err := os.ReadFile(source)
	if err != nil || string(data) != "new" {
		t.Fatal("uncommitted artifact not withdrawn", err)
	}
	files, err := os.ReadDir(dist)
	if err != nil || len(files) != 2 {
		t.Fatal("publication intermediates retained", files, err)
	}
}

func TestPublishRollsBackWhenChecksumsCannotBePublished(t *testing.T) {
	for _, name := range []string{"Kobashi.exe", "Kobashi.app"} {
		for _, existing := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/new", true: "/existing"}[existing], func(t *testing.T) {
				dist := t.TempDir()
				scratch := t.TempDir()
				file := name
				if name == "Kobashi.app" {
					file = filepath.Join(name, "Contents", "Info.plist")
				}
				writeReleaseFixture(t, scratch, map[string]string{file: "new release"})
				if existing {
					writeReleaseFixture(t, dist, map[string]string{file: "previous release"})
				}
				// A directory at the manifest path makes the final replacement fail.
				writeReleaseFixture(t, dist, map[string]string{
					"SHA256SUMS.txt/keep": "previous manifest placeholder",
				})
				if err := publish(dist, filepath.Join(scratch, name), name); err == nil {
					t.Fatal("checksum publication failure was ignored")
				}
				if existing {
					data, err := os.ReadFile(filepath.Join(dist, file))
					if err != nil || string(data) != "previous release" {
						t.Fatal("previous release not restored", string(data), err)
					}
				} else if _, err := os.Lstat(filepath.Join(dist, name)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("new release retained without checksums", err)
				}
				data, err := os.ReadFile(filepath.Join(dist, "SHA256SUMS.txt", "keep"))
				if err != nil || string(data) != "previous manifest placeholder" {
					t.Fatal("manifest target changed", err)
				}
				files, err := os.ReadDir(dist)
				want := 1
				if existing {
					want++
				}
				if err != nil || len(files) != want {
					t.Fatal("publication intermediates retained", files, err)
				}
			})
		}
	}
}

func TestReplaceArtifactKeepsRecoveryCopyWhenRollbackFails(t *testing.T) {
	dist := t.TempDir()
	source := filepath.Join(t.TempDir(), "new.exe")
	target := filepath.Join(dist, "Kobashi.exe")
	writeReleaseFixture(t, dist, map[string]string{"Kobashi.exe": "previous"})
	if err := os.WriteFile(source, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	commitErr := errors.New("manifest replacement failed")
	err := replaceArtifact(source, target, func() error {
		return errors.Join(commitErr, os.Mkdir(source, 0700))
	})
	if !errors.Is(err, commitErr) || !strings.Contains(err.Error(), "recovery directory kept at") {
		t.Fatal("rollback failure not reported", err)
	}
	files, err := os.ReadDir(dist)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, file := range files {
		if !file.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dist, file.Name(), "Kobashi.exe"))
		if err != nil || string(data) != "previous" {
			t.Fatal("recovery copy missing", err)
		}
		found = true
	}
	if !found {
		t.Fatal("recovery directory missing")
	}
}

func TestPublishNativeRuntimeAliasesStayInsideApp(t *testing.T) {
	root := t.TempDir()
	app := filepath.Join(root, "built", "Kobashi.app")
	runtimeDir := filepath.Join(app, "Contents", "Resources", "Runtime")
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "libengine.1.0.dylib"), []byte("native-library"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("libengine.1.0.dylib", filepath.Join(runtimeDir, "libengine.1.dylib")); err != nil {
		t.Fatal(err)
	}
	dist := filepath.Join(root, "dist")
	if err := publish(dist, app, "Kobashi.app"); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dist, "Kobashi.app", "Contents", "Resources", "Runtime", "libengine.1.dylib")
	if link, err := os.Readlink(alias); err != nil || link != "libengine.1.0.dylib" {
		t.Fatal("native alias was not preserved", link, err)
	}
	if err := os.Symlink("../../../../outside.dylib", filepath.Join(runtimeDir, "escape.dylib")); err != nil {
		t.Fatal(err)
	}
	if err := publish(dist, app, "Kobashi.app"); err == nil {
		t.Fatal("external runtime symlink accepted")
	}
	if _, err := os.ReadFile(alias); err != nil {
		t.Fatal("failed publication damaged existing app", err)
	}
}
