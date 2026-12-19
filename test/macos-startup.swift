func check(_ condition: @autoclosure () -> Bool, _ message: String) {
    guard condition() else {
        fputs("FAIL: \(message)\n", stderr)
        exit(1)
    }
    print("PASS: \(message)")
}

class StartupProtocol: URLProtocol {
    enum Mode { case waiting, connected, signedOut, refused, wrongServer, unauthorized, malformed, backendError, settingsError }
    static let lock = NSLock()
    static var mode = Mode.waiting
    static var initialRefusals = 1
    static var statusRequests = 0

    static func configure(_ value: Mode) {
        lock.lock()
        mode = value
        lock.unlock()
    }

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func stopLoading() {}

    override func startLoading() {
        let path = request.url!.path
        let isStatus = path == "/api/status"
        Self.lock.lock()
        let mode = Self.mode
        let refuse = isStatus && (Self.initialRefusals > 0 || mode == .refused)
        if isStatus {
            Self.statusRequests += 1
            if Self.initialRefusals > 0 { Self.initialRefusals -= 1 }
        }
        Self.lock.unlock()
        if refuse {
            client?.urlProtocol(self, didFailWithError: URLError(.cannotConnectToHost))
            return
        }
        var payload: [String: Any]
        if isStatus {
            payload = ["ready": mode != .waiting, "connected": mode != .signedOut,
                       "username": "example", "version": "2.1.7", "antigravityEnabled": false, "freefallEnabled": false]
        } else if path == "/api/start" {
            payload = ["user_code": "WXYZ-1234", "device_code": "mock-device",
                       "verification_uri": "https://github.com/login/device", "interval": 5, "expires_in": 900]
        } else {
            payload = ["closeToTray": true, "startAtLogin": false]
        }
        var code = 200
        if isStatus, mode == .backendError { payload["error"] = "Client configuration failed." }
        if isStatus, mode == .unauthorized { code = 401; payload = ["error": "Control authentication failed."] }
        if path == "/api/settings", mode == .settingsError { code = 500; payload = ["error": "Settings unavailable."] }
        let headers = mode == .wrongServer && isStatus ? [:] : ["X-Kobashi-Native": "1"]
        let response = HTTPURLResponse(url: request.url!, statusCode: code, httpVersion: "HTTP/1.1", headerFields: headers)!
        let data = mode == .malformed && isStatus
            ? Data("not JSON".utf8) : try! JSONSerialization.data(withJSONObject: payload)
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: data)
        client?.urlProtocolDidFinishLoading(self)
    }
}

class StartupCheckDelegate: AppDelegate {
    override func applicationDidFinishLaunching(_ notification: Notification) {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/bin/cat")
        let input = Pipe()
        process.standardInput = input
        process.standardOutput = FileHandle.nullDevice
        do { try process.run() } catch { check(false, "The disposable child starts: \(error)") }
        serverProcess = process
        serverInput = input
        let configuration = URLSessionConfiguration.ephemeral
        configuration.protocolClasses = [StartupProtocol.self]
        localSession = URLSession(configuration: configuration)
        check(createWindow(), "The isolated startup window loads")
        if let expected = ProcessInfo.processInfo.environment["KOBASHI_TEST_SCREEN_ID"] {
            let display = window.screen?.deviceDescription[NSDeviceDescriptionKey("NSScreenNumber")] as? NSNumber
            check(display?.stringValue == expected, "The test window stays on the requested display")
        }
        check(currentView == "starting" && (controls["startingText"] as? NSTextField)?.stringValue == "Starting..." &&
              (controls["startingText"] as? NSTextField)?.accessibilityLabel() == "Starting..." &&
              (controls["startingText"] as? NSTextField)?.accessibilityRole() == .staticText &&
              (controls["startingText"] as? NSTextField)?.alignment == .center &&
              window.firstResponder !== controls["connect"] &&
              controls.filter { !$0.value.isHidden }.map { $0.key } == ["startingText"],
              "Startup shows only centered, accessible text without buttons or decorations (visible: \(controls.filter { !$0.value.isHidden }.map { $0.key }), role: \((controls["startingText"] as? NSTextField)?.accessibilityRole() as Any), label: \((controls["startingText"] as? NSTextField)?.accessibilityLabel() as Any))")
        let content = window.contentView!
        let bitmap = content.bitmapImageRepForCachingDisplay(in: content.bounds)!
        content.cacheDisplay(in: content.bounds, to: bitmap)
        let pixels = bitmap.converting(to: .sRGB, renderingIntent: .relativeColorimetric)!
        let background = NativeColors.current.background.usingColorSpace(.sRGB)!
        let scale = CGFloat(pixels.pixelsWide) / content.bounds.width
        let footerBottom = Int(content.bounds.height) - 8
        check((Array(24..<72) + Array((footerBottom - 18)..<footerBottom)).allSatisfy { y in
            (24..<376).allSatisfy { x in
                let pixel = pixels.colorAt(x: Int(CGFloat(x) * scale), y: Int(CGFloat(y) * scale))!
                if NativeColors.usesGlass { return pixel.alphaComponent < 0.02 }
                return abs(pixel.redComponent - background.redComponent) < 0.02 &&
                    abs(pixel.greenComponent - background.greenComponent) < 0.02 &&
                    abs(pixel.blueComponent - background.blueComponent) < 0.02
            }
        }, "Startup leaves the header and footer blank, including the painted brand mark")
        connect()
        check(!busy && StartupProtocol.statusRequests == 0, "Sign-in cannot race saved-login initialization")
        poll(.waiting) {
            check(self.currentView == "starting" && !self.bridgeReady && !self.startupHandled &&
                  self.notice.isEmpty && self.refreshError.isEmpty && StartupProtocol.statusRequests == 2,
                  "An initial connection refusal retries silently and incomplete initialization keeps waiting")
            self.poll(.connected) {
                check(self.currentView == "connected" && self.bridgeReady && self.startupHandled &&
                      self.controls["connect"]?.isHidden == true && self.controls["claude"]?.isHidden == false,
                      "Restored login opens the connected screen only after initialization")
                check((self.controls["antigravity"] as? NativeButton)?.bridgeStatusText == "Paused" &&
                      (self.controls["freefall"] as? NativeButton)?.bridgeStatusText == "Paused",
                      "Disabled Google Antigravity and Freefall use the same Paused text as Codex")
                self.poll(.signedOut) {
                    check(self.currentView == "device" && !self.addingAccount &&
                          self.controls["cancelAccount"]?.isHidden == true &&
                          self.controls["settings"]?.isHidden == false &&
                          self.controls["githubDeviceTitle"]?.frame.minX == 24 &&
                          self.controls["copy"]?.isHidden == false &&
                          self.controls["browser"]?.isHidden == false &&
                          (self.controls["copy"] as? NSButton)?.action == #selector(AppDelegate.copyCode) &&
                          (self.controls["browser"] as? NSButton)?.action == #selector(AppDelegate.openGitHub),
                          "A signed-out user with no saved accounts goes straight to the GitHub device login page with separate Copy and URL actions")
                    self.checkFailures()
                }
            }
        }
    }

    func poll(_ mode: StartupProtocol.Mode, _ completion: @escaping () -> Void) {
        StartupProtocol.configure(mode)
        refresh()
        awaitRefresh(Date().addingTimeInterval(3), completion)
    }

    func awaitRefresh(_ deadline: Date, _ completion: @escaping () -> Void) {
        if Date() >= deadline { check(false, "The isolated refresh stays bounded") }
        if refreshing {
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.01) { self.awaitRefresh(deadline, completion) }
        } else {
            completion()
        }
    }

    func checkFailures() {
        bridgeReady = false
        currentView = "starting"
        startupDeadline = Date.distantPast
        poll(.refused) {
            check(self.refreshError.contains("Kobashi's local bridge") && self.notice.isEmpty &&
                  self.controls["startingText"]?.isHidden == true &&
                  self.controls.filter { !$0.value.isHidden }.map { $0.key } == ["notice"] &&
                  (self.controls["notice"] as? NSTextField)?.stringValue == self.refreshError,
                  "An expired startup retry displays the actual local-bridge failure")
            self.poll(.connected) {
                check(self.refreshError.isEmpty && self.notice.isEmpty && self.controls["notice"]?.isHidden == true,
                      "A successful refresh clears an old connection error even after settings initialized")
                self.notice = "Could not enable bridge."
                self.poll(.connected) {
                    check(self.notice == "Could not enable bridge." &&
                          (self.controls["notice"] as? NSTextField)?.stringValue == self.notice,
                          "Polling success never clears an actionable operation error")
                    self.notice = ""
                    self.poll(.backendError) {
                        check((self.controls["notice"] as? NSTextField)?.stringValue == "Client configuration failed.",
                              "Real backend initialization errors stay visible")
                        self.poll(.settingsError) {
                            check(self.refreshError == "Settings unavailable.", "Settings polling errors remain explicit")
                            self.poll(.connected) {
                                check(self.refreshError.isEmpty && self.controls["notice"]?.isHidden == true,
                                      "Recovered settings polling errors clear without a success notice")
                                self.checkInvalidResponses([.wrongServer, .unauthorized, .malformed])
                            }
                        }
                    }
                }
            }
        }
    }

    func checkInvalidResponses(_ modes: [StartupProtocol.Mode]) {
        guard let mode = modes.first else { finish(); return }
        bridgeReady = false
        currentView = "starting"
        startupDeadline = Date().addingTimeInterval(10)
        let count = StartupProtocol.statusRequests
        poll(mode) {
            check(!self.refreshError.isEmpty && StartupProtocol.statusRequests == count + 1,
                  "Port conflicts, authentication failures, and invalid responses are not hidden by startup retries")
            check(self.window.contentView?.bounds.size == windowSize &&
                  self.controls["codex"]?.frame.minY == 109 && self.controls["project"] == nil,
                  "Startup and error states preserve the fixed window and anchored footer")
            self.checkInvalidResponses(Array(modes.dropFirst()))
        }
    }

    func finish() {
        serverInput?.fileHandleForWriting.closeFile()
        serverProcess?.waitUntilExit()
        poll(.connected) {
            check(self.refreshError == "The native bridge is not running.",
                  "A stopped child is reported immediately rather than retried as startup")
            self.localSession.invalidateAndCancel()
            print("PASS: Native startup, login readiness, error recovery, and Paused status")
            exit(0)
        }
    }
}

let application = NSApplication.shared
application.setActivationPolicy(.regular)
let startup = StartupCheckDelegate()
application.delegate = startup
DispatchQueue.main.asyncAfter(deadline: .now() + 15) { check(false, "The isolated startup checks finish before timeout") }
application.run()
