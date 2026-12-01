package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

func main() {
	target := flag.String("target", runtime.GOOS, "windows or darwin")
	destination := flag.String("output", "", "Directory for finished artifacts; default: dist")
	storeScreenshots := flag.Bool("store-screenshots", false, "Capture the current native window compositor for store assets")
	testLocalization := flag.Bool("test-mac-localization", false, "Run offscreen native localization/menu checks and optional screenshot capture")
	testMac := flag.Bool("test-mac", false, "Run isolated Cocoa lifecycle checks on macOS")
	testMacCase := flag.String("test-mac-case", "", "Run one isolated Cocoa harness from test/")
	testArtwork := flag.Bool("test-mac-artwork", false, "Run offscreen Cocoa artwork checks without opening windows")
	testAccounts := flag.Bool("test-mac-accounts", false, "Run isolated Cocoa account-switcher checks")
	testContext := flag.Bool("test-mac-context", false, "Run isolated Cocoa local-context slider checks")
	smoke := flag.Bool("smoke", false, "Run the interactive isolated Cocoa smoke check")
	flag.Parse()
	var err error
	if *testMacCase != "" {
		err = checkMacHarness(*testMacCase)
	} else if *storeScreenshots {
		err = checkMacHarness("macos-store-screenshots.swift")
	} else if *testLocalization {
		err = checkMacHarness("macos-localization.swift")
	} else if *testContext {
		err = checkMacHarness("macos-context.swift")
	} else if *testAccounts {
		err = checkMacHarness("macos-accounts.swift")
	} else if *testArtwork {
		err = checkMacHarness("macos-artwork.swift")
	} else if *testMac {
		err = checkMac(*smoke)
	} else {
		err = build(*target, *destination)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
func resolvedLocation(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	suffix := []string{}
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			return filepath.Join(append([]string{resolved}, suffix...)...), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", err
		}
		suffix = append([]string{filepath.Base(path)}, suffix...)
		path = parent
	}
}
func localPath(path, source string) (string, error) {
	resolved, err := resolvedLocation(path)
	if err != nil {
		return "", err
	}
	source, err = resolvedLocation(source)
	if err != nil {
		return "", err
	}
	if within(resolved, source) {
		return "", fmt.Errorf("build scratch must be outside the checkout: %s", path)
	}
	normalized := strings.ToLower(strings.ReplaceAll(resolved, `\`, "/"))
	for _, part := range strings.Split(normalized, "/") {
		if strings.HasPrefix(part, "onedrive") {
			return "", fmt.Errorf("build scratch must be outside OneDrive: %s", path)
		}
	}
	if strings.Contains(normalized, "/library/cloudstorage/") {
		return "", fmt.Errorf("cloud-backed scratch is not allowed: %s", path)
	}
	for _, key := range []string{"OneDrive", "OneDriveConsumer", "OneDriveCommercial"} {
		if value := os.Getenv(key); value != "" {
			root, e := resolvedLocation(value)
			if e != nil {
				return "", e
			}
			if within(resolved, root) {
				return "", fmt.Errorf("cloud-backed scratch is not allowed: %s", path)
			}
		}
	}
	return resolved, nil
}
func copyFile(source, target string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	output, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	_, err = io.Copy(output, input)
	closeErr := output.Close()
	return errors.Join(err, closeErr)
}
func copyTree(source, target string) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(target, rel), 0700)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("build source contains a symlink: %s", path)
		}
		return copyFile(path, filepath.Join(target, rel))
	})
}
func envWith(env []string, key, value string) []string {
	out := []string{}
	for _, s := range env {
		if !strings.HasPrefix(strings.ToUpper(s), strings.ToUpper(key)+"=") {
			out = append(out, s)
		}
	}
	return append(out, key+"="+value)
}
func run(workspace string, env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = workspace
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
func build(target, destination string) error {
	if !slices.Contains([]string{"windows", "darwin"}, target) {
		return errors.New("target must be windows or darwin")
	}
	if target == "darwin" && runtime.GOOS != "darwin" {
		return errors.New("a macOS host with Xcode Command Line Tools is required to build the Cocoa app")
	}
	source, err := os.Getwd()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(source, "package.json"))
	if err != nil {
		return err
	}
	var pkg struct{ Version string }
	if err = json.Unmarshal(data, &pkg); err != nil || pkg.Version == "" {
		return errors.New("package.json must contain the app version")
	}
	scratchRoot := os.Getenv("KOBASHI_BUILD_TMPDIR")
	if scratchRoot == "" {
		scratchRoot = os.TempDir()
	}
	scratchRoot, err = localPath(scratchRoot, source)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(scratchRoot, 0700); err != nil {
		return err
	}
	workspace, err := os.MkdirTemp(scratchRoot, "modelbridge-native-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workspace)
	fmt.Println("Native build workspace:", workspace)
	for _, name := range []string{"go.mod", "go.sum", "package.json"} {
		if err = copyFile(filepath.Join(source, name), filepath.Join(workspace, name)); err != nil {
			return err
		}
	}
	for _, name := range []string{"cmd", "internal", "macos"} {
		if err = copyTree(filepath.Join(source, name), filepath.Join(workspace, name)); err != nil {
			return err
		}
	}
	for _, name := range []string{"native.go", "modelbridge-icon.ico", "modelbridge-icon.png", "github.png", "claude.png", "codex.png", "workbuddy.png", "antigravity.png"} {
		if err = copyFile(filepath.Join(source, "assets", name), filepath.Join(workspace, "assets", name)); err != nil {
			return err
		}
	}
	env := envWith(os.Environ(), "CGO_ENABLED", "0")
	env = envWith(env, "GOTOOLCHAIN", "local")
	env = envWith(env, "GOCACHE", filepath.Join(workspace, "go-cache"))
	env = envWith(env, "GOMODCACHE", filepath.Join(workspace, "go-mod-cache"))
	scratch := filepath.Join(workspace, "tmp")
	if err = os.MkdirAll(scratch, 0700); err != nil {
		return err
	}
	env = envWith(env, "TMPDIR", scratch)
	env = envWith(env, "TMP", scratch)
	env = envWith(env, "TEMP", scratch)
	env = envWith(env, "CLANG_MODULE_CACHE_PATH", filepath.Join(workspace, "clang-module-cache"))
	output := filepath.Join(workspace, "output")
	if err = os.MkdirAll(output, 0700); err != nil {
		return err
	}
	name := "ModelBridge.exe"
	if target == "windows" {
		icon, readErr := os.ReadFile(filepath.Join(workspace, "assets", "modelbridge-icon.ico"))
		if readErr != nil {
			return readErr
		}
		if err = writeWindowsResources(filepath.Join(workspace, "cmd", "modelbridge", "resources_windows_amd64.syso"), icon, pkg.Version); err != nil {
			return err
		}
		winEnv := envWith(env, "GOOS", "windows")
		winEnv = envWith(winEnv, "GOARCH", "amd64")
		if err = run(workspace, winEnv, "go", "build", "-trimpath", "-ldflags", "-s -w -H=windowsgui -X main.Version="+pkg.Version, "-o", filepath.Join(output, name), "./cmd/modelbridge"); err != nil {
			return err
		}
	} else {
		name = "ModelBridge.app"
		if err = buildMac(workspace, output, env, pkg.Version); err != nil {
			return err
		}
	}
	if destination == "" {
		destination = filepath.Join(source, "dist")
	}
	destination, err = filepath.Abs(destination)
	if err != nil {
		return err
	}
	if err = publish(destination, filepath.Join(output, name), name); err != nil {
		return err
	}
	fmt.Println("Built:", filepath.Join(destination, name))
	return nil
}
func buildMac(workspace, output string, env []string, version string) error {
	app := filepath.Join(output, "ModelBridge.app", "Contents")
	binaries := filepath.Join(app, "Resources", "bin")
	if err := os.MkdirAll(binaries, 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(app, "MacOS"), 0700); err != nil {
		return err
	}
	for _, name := range []string{"modelbridge-icon.png", "github.png", "claude.png", "codex.png", "workbuddy.png", "antigravity.png"} {
		if err := copyFile(filepath.Join(workspace, "assets", name), filepath.Join(app, "Resources", name)); err != nil {
			return err
		}
	}
	// Build-time staging only: the installed app includes a small native engine.
	runtimeCommand := exec.Command("go", "run", "./cmd/app-store-runtime", "--home", filepath.Join(workspace, "runtime-home"))
	runtimeCommand.Dir = workspace
	runtimeCommand.Env = env
	runtimeCommand.Stderr = os.Stderr
	runtimePath, err := runtimeCommand.Output()
	if err != nil {
		return fmt.Errorf("prepare native model runtime: %w", err)
	}
	if err := copyNativeRuntime(strings.TrimSpace(string(runtimePath)), filepath.Join(app, "Resources", "Runtime")); err != nil {
		return err
	}
	swiftBinaries := []string{}
	for _, architecture := range []string{"arm64", "amd64"} {
		childEnv := envWith(env, "GOOS", "darwin")
		childEnv = envWith(childEnv, "GOARCH", architecture)
		binary := "modelbridge-arm64"
		swiftArch := "arm64"
		if architecture == "amd64" {
			binary = "modelbridge-x64"
			swiftArch = "x86_64"
		}
		if err := run(workspace, childEnv, "go", "build", "-trimpath", "-ldflags", "-s -w -X main.Version="+version, "-o", filepath.Join(binaries, binary), "./cmd/modelbridge"); err != nil {
			return err
		}
		swift := filepath.Join(output, "cocoa-"+architecture)
		if err := run(workspace, env, "xcrun", "--toolchain", "XcodeDefault", "swiftc", "-O", "-module-cache-path", filepath.Join(workspace, "swift-module-cache"), "-framework", "Cocoa", "-target", swiftArch+"-apple-macos13", "macos/main.swift", "-o", swift); err != nil {
			return err
		}
		swiftBinaries = append(swiftBinaries, swift)
	}
	if err := run(workspace, env, "lipo", "-create", swiftBinaries[0], swiftBinaries[1], "-output", filepath.Join(app, "MacOS", "ModelBridge")); err != nil {
		return err
	}
	if err := run(workspace, env, "xcrun", "--toolchain", "XcodeDefault", "swift", "-module-cache-path", filepath.Join(workspace, "swift-module-cache"), "macos/icon.swift", filepath.Join(workspace, "assets", "modelbridge-icon.png"), filepath.Join(output, "AppIcon.iconset")); err != nil {
		return err
	}
	if err := run(workspace, env, "iconutil", "-c", "icns", filepath.Join(output, "AppIcon.iconset"), "-o", filepath.Join(app, "Resources", "AppIcon.icns")); err != nil {
		return err
	}
	if err := copyFile(filepath.Join(workspace, "internal", "localization", "catalog.json"), filepath.Join(app, "Resources", "catalog.json")); err != nil {
		return err
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>CFBundleName</key><string>ModelBridge</string><key>CFBundleDisplayName</key><string>ModelBridge</string>
<key>CFBundleIdentifier</key><string>com.pomegram.modelbridge</string><key>CFBundleVersion</key><string>` + version + `</string>
<key>CFBundleShortVersionString</key><string>` + version + `</string><key>CFBundleExecutable</key><string>ModelBridge</string>
<key>CFBundleIconFile</key><string>AppIcon</string><key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleDevelopmentRegion</key><string>en</string><key>CFBundleLocalizations</key><array><string>en</string><string>zh-Hans</string><string>zh-Hant</string><string>ja</string><string>ko</string><string>de</string><string>fr</string><string>pt-BR</string><string>es</string><string>ar</string><string>hi</string><string>ru</string><string>vi</string></array>
<key>LSMinimumSystemVersion</key><string>13.0</string><key>NSHighResolutionCapable</key><true/>
<key>NSAppTransportSecurity</key><dict><key>NSAllowsLocalNetworking</key><true/></dict></dict></plist>`
	return os.WriteFile(filepath.Join(app, "Info.plist"), []byte(plist), 0600)
}
func checksum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func releaseChecksums(path, name string) ([]string, error) {
	lines := []string{}
	err := filepath.WalkDir(path, func(file string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			if _, err := nativeReleaseLink(path, file); err != nil {
				return err
			}
		} else if !entry.Type().IsRegular() {
			return fmt.Errorf("release contains a non-regular file: %s", file)
		}
		rel, err := filepath.Rel(path, file)
		if err != nil {
			return err
		}
		release := name
		if rel != "." {
			release = filepath.ToSlash(filepath.Join(name, rel))
		}
		sum, err := checksum(file)
		if err != nil {
			return err
		}
		lines = append(lines, sum+"  "+release)
		return nil
	})
	return lines, err
}
func replaceArtifact(source, target string, commit func() error) error {
	backup, err := os.MkdirTemp(filepath.Dir(target), "."+filepath.Base(target)+"-*.old")
	if err != nil {
		return err
	}
	previous := filepath.Join(backup, filepath.Base(target))
	hadPrevious := false
	if _, err = os.Lstat(target); err == nil {
		if err = replaceRelease(target, previous); err != nil {
			return errors.Join(err, os.Remove(backup))
		}
		hadPrevious = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.Join(err, os.Remove(backup))
	}
	restore := func(cause error) error {
		if hadPrevious {
			if rollbackErr := replaceRelease(previous, target); rollbackErr != nil {
				return fmt.Errorf("replace artifact: %w; restore failed: %w; previous artifact kept at %s", cause, rollbackErr, previous)
			}
		}
		return errors.Join(cause, os.Remove(backup))
	}
	if err = replaceRelease(source, target); err != nil {
		return restore(err)
	}
	if err = commit(); err != nil {
		if rollbackErr := replaceRelease(target, source); rollbackErr != nil {
			return fmt.Errorf("commit artifact: %w; withdraw failed: %w; recovery directory kept at %s", err, rollbackErr, backup)
		}
		return restore(err)
	}
	return os.RemoveAll(backup)
}
func publish(dir, built, name string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Stat(built)
	if err != nil {
		return err
	}
	temp, err := os.MkdirTemp(dir, "."+name+"-*.tmp")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	staged := filepath.Join(temp, name)
	if info.IsDir() {
		err = copyAppArtifact(built, staged)
	} else {
		err = copyFile(built, staged)
	}
	if err != nil {
		return err
	}
	expected, err := releaseChecksums(built, name)
	if err != nil {
		return err
	}
	copied, err := releaseChecksums(staged, name)
	if err != nil {
		return err
	}
	if !slices.Equal(copied, expected) {
		return errors.New("release copy checksum mismatch")
	}
	lines := []string{}
	for _, release := range []string{"ModelBridge.exe", "ModelBridge.app"} {
		if release == name {
			lines = append(lines, expected...)
			continue
		}
		existing, err := releaseChecksums(filepath.Join(dir, release), release)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		lines = append(lines, existing...)
	}
	sums, err := os.CreateTemp(dir, ".SHA256SUMS-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(sums.Name())
	_, err = sums.WriteString(strings.Join(lines, "\n") + "\n")
	closeErr := sums.Close()
	if err = errors.Join(err, closeErr); err != nil {
		return err
	}
	err = replaceArtifact(staged, filepath.Join(dir, name), func() error {
		if err := replaceRelease(sums.Name(), filepath.Join(dir, "SHA256SUMS.txt")); err != nil {
			return fmt.Errorf("publish checksums: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("publish %s: %w; use -output to save elsewhere without stopping a running app", filepath.Join(dir, name), err)
	}
	return nil
}

func copyNativeRuntime(source, target string) error {
	if err := os.MkdirAll(target, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		from, to := filepath.Join(source, entry.Name()), filepath.Join(target, entry.Name())
		if entry.Type()&os.ModeSymlink != 0 {
			link, err := os.Readlink(from)
			if err != nil {
				return err
			}
			if filepath.Base(link) != link {
				return errors.New("native runtime contains an external symlink")
			}
			if err = os.Symlink(link, to); err != nil {
				return err
			}
		} else {
			if entry.IsDir() {
				return errors.New("unexpected directory in native runtime")
			}
			if err = copyFile(from, to); err != nil {
				return err
			}
			if entry.Name() == "llama-server" || strings.HasSuffix(entry.Name(), ".dylib") {
				if err = os.Chmod(to, 0700); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Only native-runtime dylib aliases are permitted in a finished app. Source
// snapshots continue to reject all symlinks through copyTree.
func nativeReleaseLink(root, path string) (string, error) {
	runtimeRoot := filepath.Join(root, "Contents", "Resources", "Runtime")
	link, err := os.Readlink(path)
	if err != nil {
		return "", err
	}
	if filepath.Dir(path) != runtimeRoot || filepath.Base(link) != link || !strings.HasSuffix(link, ".dylib") {
		return "", fmt.Errorf("release contains an external or unsupported link: %s", path)
	}
	target, err := filepath.EvalSymlinks(path)
	realRoot, rootErr := filepath.EvalSymlinks(runtimeRoot)
	if err != nil || rootErr != nil || !within(target, realRoot) {
		return "", fmt.Errorf("runtime link leaves app bundle: %s", path)
	}
	info, err := os.Stat(target)
	if err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("runtime link is not a library file: %s", path)
	}
	return link, nil
}
func copyAppArtifact(source, target string) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		to := filepath.Join(target, rel)
		if entry.IsDir() {
			return os.MkdirAll(to, 0700)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			link, err := nativeReleaseLink(source, path)
			if err != nil {
				return err
			}
			return os.Symlink(link, to)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unsupported artifact file: %s", path)
		}
		return copyFile(path, to)
	})
}
