package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

func checkMac(smoke bool) error {
	if !smoke {
		for _, test := range []string{"macos-artwork.swift", "macos-localization.swift", "macos-startup.swift", "macos-toggles.swift", "macos-appearance.swift", "macos-accounts.swift", "macos-context.swift"} {
			if err := checkMacHarness(test); err != nil {
				return err
			}
		}
	}
	test := "macos-lifecycle.swift"
	if smoke {
		test = "macos-smoke.swift"
	}
	return checkMacHarness(test)
}

func checkMacHarness(test string) error {
	if runtime.GOOS != "darwin" {
		return errors.New("Cocoa lifecycle checks require a macOS graphical login session")
	}
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	temp, err := localPath(os.TempDir(), root)
	if err != nil {
		return err
	}
	workspace, err := os.MkdirTemp(temp, "modelbridge-cocoa-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workspace)
	source, err := os.ReadFile(filepath.Join(root, "macos", "main.swift"))
	if err != nil {
		return err
	}
	source = []byte(strings.ReplaceAll(string(source), "\r\n", "\n"))
	if display := os.Getenv("KOBASHI_TEST_SCREEN_ID"); display != "" {
		if _, err := strconv.ParseUint(display, 10, 32); err != nil {
			return errors.New("KOBASHI_TEST_SCREEN_ID must be a numeric macOS display ID")
		}
		position := "        window.center()"
		if strings.Count(string(source), position) != 1 {
			return errors.New("Cocoa test window position not found")
		}
		placement := `
        guard let screen = NSScreen.screens.first(where: {
            ($0.deviceDescription[NSDeviceDescriptionKey("NSScreenNumber")] as? NSNumber)?.uint32Value == ` + display + `
        }) else {
            fputs("The requested test display is not connected.\n", stderr)
            exit(1)
        }
        window.collectionBehavior.insert(.moveToActiveSpace)
        window.setFrameOrigin(NSPoint(x: screen.visibleFrame.midX - window.frame.width / 2,
                                      y: screen.visibleFrame.midY - window.frame.height / 2))`
		source = []byte(strings.Replace(string(source), position, placement, 1))
	}
	entry := "\nlet app = NSApplication.shared\n"
	if strings.Count(string(source), entry) != 1 {
		return errors.New("Cocoa application entry point not found")
	}
	harness, err := os.ReadFile(filepath.Join(root, "test", test))
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(workspace, "main.swift"), append([]byte(strings.SplitN(string(source), entry, 2)[0]+"\n"), harness...), 0600); err != nil {
		return err
	}
	app := filepath.Join(workspace, "ModelBridge Lifecycle Test.app", "Contents")
	if err = os.MkdirAll(filepath.Join(app, "MacOS"), 0700); err != nil {
		return err
	}
	for _, name := range []string{"modelbridge-icon.png", "github.png", "claude.png", "codex.png", "workbuddy.png", "antigravity.png"} {
		if err = copyFile(filepath.Join(root, "assets", name), filepath.Join(app, "Resources", name)); err != nil {
			return err
		}
	}
	if err := copyFile(filepath.Join(root, "internal", "localization", "catalog.json"), filepath.Join(app, "Resources", "catalog.json")); err != nil {
		return err
	}
	plist := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleExecutable</key><string>lifecycle-check</string><key>CFBundleName</key><string>ModelBridge Lifecycle Test</string><key>CFBundleIdentifier</key><string>com.xjin6.kobashi.lifecycle-test</string><key>CFBundlePackageType</key><string>APPL</string></dict></plist>`
	if err = os.WriteFile(filepath.Join(app, "Info.plist"), []byte(plist), 0600); err != nil {
		return err
	}
	executable := filepath.Join(app, "MacOS", "lifecycle-check")
	args := []string{"--toolchain", "XcodeDefault", "swiftc", "-module-cache-path", filepath.Join(workspace, "swift-module-cache"), "-framework", "Cocoa"}
	if test == "macos-store-screenshots.swift" {
		args = append(args, "-D", "APP_STORE")
	}
	args = append(args, filepath.Join(workspace, "main.swift"), "-o", executable)
	if err = run(workspace, os.Environ(), "xcrun", args...); err != nil {
		return err
	}
	// Most fixtures assert English labels. Override only this disposable process,
	// independently of the user's language; localization fixtures select locales explicitly.
	return run(workspace, os.Environ(), executable, "-AppleLanguages", "(en)")
}
