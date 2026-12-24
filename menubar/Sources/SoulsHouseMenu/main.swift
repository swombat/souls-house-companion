// The souls.house menu bar: the owner's switch for desktop control.
//
// It holds no credentials and talks to nothing but the installed companion
// CLI. Every authority decision (including expiry) is enforced by the
// companion; if this app quits or crashes, control still turns itself off.
import AppKit
import ServiceManagement
import MenuCore

let companion = (NSHomeDirectory() as NSString).appendingPathComponent(".local/bin/souls-house-companion")
// The Computers page on souls.house names this item word for word.
let holdKey = "runCommandsHold"
let autoUpdateKey = "installUpdatesAutomatically"
let accessibilityPane = URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility")!

let clock: DateFormatter = {
    let f = DateFormatter()
    f.dateFormat = "HH:mm"
    return f
}()

// The souls.house mark (roof over a coral orb), drawn for the menu bar.
// On: the orb is filled. Off: the orb is a ring. Unknown: the ring is grey.
// The roof uses the label colour so it follows light and dark menu bars.
enum HouseMark {
    case on, off, unknown

    var toolTip: String {
        switch self {
        case .on: return "souls.house: desktop control on"
        case .off: return "souls.house: desktop control off"
        case .unknown: return "souls.house: desktop control state unknown"
        }
    }
}

let houseCoral = NSColor(srgbRed: 0xf1 / 255.0, green: 0x5d / 255.0, blue: 0x61 / 255.0, alpha: 1)

func houseMark(_ mark: HouseMark) -> NSImage {
    // Logo viewBox is 240 x 210; scale it to the menu bar's 18 pt glyph height.
    let scale: CGFloat = 18.0 / 210.0
    let size = NSSize(width: 240 * scale, height: 18)
    let image = NSImage(size: size, flipped: true) { _ in
        let roof = NSBezierPath()
        roof.move(to: NSPoint(x: 16 * scale, y: 100 * scale))
        roof.line(to: NSPoint(x: 120 * scale, y: 24 * scale))
        roof.line(to: NSPoint(x: 224 * scale, y: 100 * scale))
        roof.lineWidth = 26 * scale
        roof.lineCapStyle = .round
        roof.lineJoinStyle = .round
        NSColor.labelColor.setStroke()
        roof.stroke()

        let ringWidth = 22 * scale
        switch mark {
        case .on:
            let r = 58 * scale
            let orb = NSBezierPath(ovalIn: NSRect(x: 120 * scale - r, y: 148 * scale - r, width: 2 * r, height: 2 * r))
            houseCoral.setFill()
            orb.fill()
        case .off, .unknown:
            // Keep the ring inside the filled orb's outline so the mark doesn't grow.
            let r = 58 * scale - ringWidth / 2
            let orb = NSBezierPath(ovalIn: NSRect(x: 120 * scale - r, y: 148 * scale - r, width: 2 * r, height: 2 * r))
            orb.lineWidth = ringWidth
            (mark == .off ? houseCoral : NSColor.secondaryLabelColor).setStroke()
            orb.stroke()
        }
        return true
    }
    image.isTemplate = false
    image.accessibilityDescription = mark.toolTip
    return image
}

final class Menu: NSObject, NSMenuDelegate {
    let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
    let menu = NSMenu()
    let coordinator = Coordinator()
    let refreshQueue = DispatchQueue(label: "house.souls.menu.refresh")
    var refreshing = false
    var timer: Timer?
    var snapshot = Snapshot()
    var failedAction: String?
    var lifecycleNote: String?
    /// What setting up or updating the companion did, shown until the next change.
    var installNote: String?
    var inProgress: String?
    /// An unresolved run-commands change, kept across restarts of the menu.
    var hold: LifecycleHold? = UserDefaults.standard.string(forKey: holdKey).flatMap(LifecycleHold.init(stored:)) {
        didSet { UserDefaults.standard.set(hold?.stored, forKey: holdKey) }
    }
    /// True from the end of a run-commands change until a status read made
    /// after it lands; until then the old snapshot drives nothing.
    var awaitingRead = false
    var pairWindow: PairWindow?
    /// The newer release, when there is one.
    var newVersion: String?
    /// That release, downloaded and checked, with the directory it is in.
    var staged: (update: StagedUpdate, work: URL)?
    var staging = false
    var schedule = UpdateSchedule()
    var menuOpen = false
    /// Off until the owner turns it on.
    var autoUpdate: Bool {
        get { UserDefaults.standard.bool(forKey: autoUpdateKey) }
        set { UserDefaults.standard.set(newValue, forKey: autoUpdateKey) }
    }

    override init() {
        super.init()
        menu.delegate = self
        item.menu = menu
        // Install the companion this app carries before anything reads it.
        inProgress = "Setting up the companion"
        build()
        coordinator.change({
            let outcome = ensureCompanion(install) { runCLI($0, $1, timeout: 40) }
            var notes = [outcome.note].compactMap { $0 }
            if case .installed = outcome {
                // Only right after a fresh install; afterwards the owner's choice stands.
                if let failed = LoginItem.set(true) { notes.append(failed) }
            }
            if case .updated = outcome { DispatchQueue.main.async { self.restartIntoUpdate() } }
            if case .failed = outcome {
                // Do not register native host if companion install failed.
            } else {
                _ = runCLI(companion, ["browser", "install-host"], timeout: 15)
            }
            DispatchQueue.main.async { self.installNote = notes.isEmpty ? nil : notes.joined(separator: " · ") }
            if case .failed = outcome { return false }
            return true
        }) { _ in
            DispatchQueue.main.async {
                if !self.coordinator.busy { self.inProgress = nil }
                self.build()
                self.refresh()
            }
        }
        timer = Timer.scheduledTimer(withTimeInterval: 5, repeats: true) { [weak self] _ in self?.refresh() }
    }

    /// The old companion keeps running until it is restarted, so let a
    /// resident's running operation finish first. The menu works meanwhile.
    func restartIntoUpdate() {
        let paired = !notPaired() // unpaired, it has no operations and no status
        DispatchQueue.global(qos: .utility).async {
            if paired { waitUntilQuiet {
                object(runCLI(companion, ["status", "--json"], timeout: 8).output)?["busy"] as? Bool
            } }
            self.coordinator.change({
                let failed = restartAfterUpdate(job: "gui/\(getuid())/house.souls.companion",
                                                run: { runCLI($0, $1, timeout: 20) })
                if let failed { DispatchQueue.main.async { self.installNote = failed } }
                return failed == nil
            }) { _ in
                DispatchQueue.main.async {
                    self.build()
                    self.refresh()
                }
            }
        }
    }

    // One refresh at a time; a result read before or during a change is dropped.
    func refresh() {
        checkForUpdate()
        guard !refreshing else { return }
        refreshing = true
        let generation = coordinator.beginObservation()
        refreshQueue.async {
            let status = runCLI(companion, ["status", "--json"], timeout: 8)
            let desktop = runCLI(companion, ["desktop", "status", "--json"], timeout: 8)
            let next = makeSnapshot(status: status, desktop: desktop, clock: clock)
            DispatchQueue.main.async {
                self.refreshing = false
                if self.coordinator.isCurrent(generation) {
                    self.snapshot = next
                    self.awaitingRead = false
                    self.build()
                    self.updateAutomatically()
                }
            }
        }
    }

    func menuWillOpen(_ menu: NSMenu) {
        menuOpen = true
        checkForUpdate(menuOpened: true)
        refresh()
    }
    func menuDidClose(_ menu: NSMenu) { menuOpen = false }

    /// Asks the companion in this app (whose version is the app's) for a newer
    /// release. No answer changes nothing here; it asks again soon.
    func checkForUpdate(menuOpened: Bool = false) {
        guard inProgress == nil, schedule.shouldCheck(now: Date(), menuOpened: menuOpened) else { return }
        DispatchQueue.global(qos: .utility).async {
            let found = availableUpdate(runCLI(install.bundled, ["update", "--check", "--json"], timeout: 70))
            DispatchQueue.main.async {
                switch found {
                case let .newer(version): self.newVersion = version
                case .upToDate: self.newVersion = nil
                case .noAnswer: self.schedule.gotNoAnswer()
                }
                self.build()
            }
        }
    }

    /// The owner is in the middle of something here.
    var ownerBusy: Bool {
        menuOpen || inProgress != nil || hold != nil || awaitingRead
            || NSApp.modalWindow != nil || pairWindow?.isOpen == true
    }

    /// Runs after every status read. Downloading waits for nothing; the swap
    /// waits for a quiet moment, keeping the checked copy until there is one.
    func updateAutomatically() {
        guard autoUpdate, !staging, let newVersion else { return }
        if let staged, staged.update.version == newVersion {
            guard mayUpdateNow(snapshot, ownerBusy: ownerBusy) else { return }
            swapInStaged(automatic: true)
        } else if schedule.shouldAttempt(newVersion, now: Date()) {
            stage(automatic: true)
        }
    }

    @objc func toggleAutoUpdate() {
        autoUpdate.toggle()
        build()
    }

    /// The owner's click on "Update available".
    @objc func installUpdate() {
        guard inProgress == nil, !staging else { return }
        installNote = nil
        if let staged, staged.update.version == newVersion {
            swapInStaged(automatic: false)
        } else {
            stage(automatic: false)
        }
    }

    /// Downloads and checks the release beside the coordinator, so the rest of
    /// the menu (Turn off, Pause) keeps working meanwhile.
    func stage(automatic: Bool) {
        staging = true
        dropStaged()
        build()
        let app = Bundle.main.bundleURL
        DispatchQueue.global(qos: .utility).async {
            // A private directory on the app's own volume, so the swap is one rename.
            let work = try? FileManager.default.url(for: .itemReplacementDirectory, in: .userDomainMask,
                                                    appropriateFor: app, create: true)
            var outcome = StageOutcome.failed("Couldn't make room for the update")
            if let work, let current = appVersion(app.path) {
                outcome = stageUpdate(for: app.path, current: current, work: work.path) { runCLI($0, $1, timeout: 180) }
            }
            DispatchQueue.main.async {
                self.staging = false
                switch outcome {
                case let .ready(update):
                    self.staged = (update, work!)
                    self.newVersion = update.version
                    // An automatic one is swapped in after the next status read.
                    if !automatic { self.swapInStaged(automatic: false) }
                case let .failed(why):
                    if let work { try? FileManager.default.removeItem(at: work) }
                    self.installNote = why
                }
                self.build()
            }
        }
    }

    func dropStaged() {
        if let staged { try? FileManager.default.removeItem(at: staged.work) }
        staged = nil
    }

    /// Replaces this app with the staged release and reopens it. The new app
    /// updates the installed companion as it starts; pairing and choices stay.
    func swapInStaged(automatic: Bool) {
        guard inProgress == nil, let staged else { return }
        inProgress = "Updating souls.house"
        build()
        let app = Bundle.main.bundlePath
        var outcome = SwapOutcome.postponed
        coordinator.change({
            outcome = swapIn(staged.update, for: app, run: { runCLI($0, $1, timeout: 60) }, stillWanted: {
                guard automatic else { return true }
                // The last look: the owner's yes and what is happening here may
                // both have changed since the status read that led to this.
                let now = makeSnapshot(status: runCLI(companion, ["status", "--json"], timeout: 8),
                                       desktop: runCLI(companion, ["desktop", "status", "--json"], timeout: 8),
                                       clock: clock)
                let (wanted, open) = DispatchQueue.main.sync {
                    (self.autoUpdate, self.menuOpen || NSApp.modalWindow != nil || self.pairWindow?.isOpen == true)
                }
                return wanted && mayUpdateNow(now, ownerBusy: open)
            })
            if case .failed = outcome { return false }
            return true
        }) { _ in
            DispatchQueue.main.async {
                if !self.coordinator.busy { self.inProgress = nil }
                switch outcome {
                case .postponed: break
                case let .failed(why):
                    self.dropStaged()
                    self.installNote = why
                case .swapped:
                    self.newVersion = nil
                    self.staged = nil
                    if self.reopen(app, thenDelete: staged.work.path) {
                        NSApp.terminate(nil)
                        return
                    }
                    self.installNote = "\(staged.update.version) is installed; quit and reopen souls.house to finish"
                }
                self.build()
                self.refresh()
            }
        }
    }

    /// Leaves a small shell behind that waits for this process to quit, opens
    /// the new app and deletes the old one.
    func reopen(_ app: String, thenDelete old: String) -> Bool {
        let shell = Process()
        shell.executableURL = URL(fileURLWithPath: "/bin/sh")
        shell.arguments = ["-c", """
            while kill -0 "$1" 2>/dev/null; do sleep 0.2; done
            /usr/bin/open "$2" && rm -rf "$3"
            """, "sh", String(getpid()), app, old]
        shell.standardInput = FileHandle.nullDevice
        shell.standardOutput = FileHandle.nullDevice
        shell.standardError = FileHandle.nullDevice
        return (try? shell.run()) != nil
    }

    func build() {
        let on: Bool
        if case .on = snapshot.desktop { on = true } else { on = false }
        let mark: HouseMark = on ? .on : (snapshot.desktop == .unknown ? .unknown : .off)
        item.button?.title = ""
        item.button?.image = houseMark(mark)
        // No tooltip: build() runs on every 5-second refresh, and re-setting a
        // status item's toolTip left it stuck to the owner's cursor. The image's
        // accessibilityDescription still names the state for VoiceOver.
        menu.removeAllItems()
        if let installNote {
            menu.addItem(disabled(installNote))
        }
        if !snapshot.companionReachable && notPaired() {
            menu.addItem(disabled("This Mac isn't paired yet"))
            menu.addItem(action("Pair this Mac…", #selector(pairThisMac)))
        } else if !snapshot.companionReachable {
            menu.addItem(disabled("Companion not answering"))
        }
        switch snapshot.desktop {
        case let .on(until, untilOff):
            if untilOff {
                menu.addItem(disabled("Desktop control: on until turned off"))
            } else if let until {
                menu.addItem(disabled("Desktop control: on until \(clock.string(from: until))"))
            }
        case .off:
            menu.addItem(disabled("Desktop control: off"))
        case .unknown:
            menu.addItem(disabled("Desktop control: unknown"))
        }
        if let inProgress {
            menu.addItem(disabled("\(inProgress)…"))
        } else {
            switch snapshot.desktop {
            case .on, .unknown:
                // In doubt, offer only the safe direction.
                menu.addItem(action("Turn off", #selector(turnOff)))
            case .off:
                menu.addItem(action("Turn on for 15 minutes", #selector(on15)))
                menu.addItem(action("Turn on for 1 hour", #selector(on60)))
                menu.addItem(action("Turn on until I turn it off", #selector(onUntilOff)))
            }
        }
        if let failedAction {
            menu.addItem(disabled("Could not \(failedAction)"))
        }
        menu.addItem(.separator())
        switch snapshot.trusted {
        case .some(true):
            menu.addItem(disabled("Accessibility: granted"))
        case .some(false):
            menu.addItem(disabled("Accessibility: needs you"))
            menu.addItem(action("Ask for Accessibility", #selector(requestAccessibility)))
            menu.addItem(action("Open Accessibility settings…", #selector(openAccessibility)))
        case .none:
            menu.addItem(disabled("Accessibility: not known"))
            menu.addItem(action("Open Accessibility settings…", #selector(openAccessibility)))
        }
        menu.addItem(.separator())
        let browserItem = NSMenuItem(
            title: "Let residents use Chrome",
            action: (snapshot.companionReachable && inProgress == nil) ? #selector(toggleBrowser) : nil,
            keyEquivalent: ""
        )
        browserItem.target = self
        browserItem.state = snapshot.browserEnabled == true ? .on : .off
        browserItem.isEnabled = snapshot.companionReachable && inProgress == nil
        menu.addItem(browserItem)
        menu.addItem(action("Add to Chrome…", #selector(addToChrome)))
        menu.addItem(.separator())
        // Only for a Mac that hasn't said yes yet: paired before the companion
        // could take on later residents, or given a hand-written policy.
        if snapshot.laterResidents == false, inProgress == nil {
            menu.addItem(action("Include residents added later…", #selector(includeLaterResidents)))
        }
        // Run commands: the Mac's own half of the permission. The house's
        // Run commands switch is per resident; this is the local opt-in that
        // the companion checks before running anything. What is offered is
        // decided in MenuCore (lifecycleMenuItems) so it can be tested.
        let items = lifecycleMenuItems(executeAccepted: snapshot.executeAccepted, paused: snapshot.paused,
                                       busy: inProgress != nil, awaitingRead: awaitingRead,
                                       hold: hold, note: lifecycleNote)
        for entry in items {
            switch entry {
            case let .runCommands(checked, enabled):
                let i = NSMenuItem(title: entry.title, action: enabled ? #selector(toggleRunCommands) : nil,
                                   keyEquivalent: "")
                i.target = self
                i.state = checked ? .on : .off
                i.isEnabled = enabled
                menu.addItem(i)
            case .note:
                menu.addItem(disabled(entry.title))
            case .tryTurnOffAgain, .turnOffInstead:
                menu.addItem(action(entry.title, #selector(resolveByTurningOff)))
            case .checkAgain:
                menu.addItem(action(entry.title, #selector(resolveByChecking)))
            case .pauseOrResume:
                menu.addItem(.separator())
                menu.addItem(action(entry.title, #selector(togglePause)))
            }
        }
        if let last = snapshot.lastAction {
            menu.addItem(.separator())
            menu.addItem(disabled(last))
        }
        menu.addItem(.separator())
        if let newVersion {
            if staging {
                menu.addItem(disabled("Downloading \(newVersion)…"))
            } else if inProgress != nil {
                menu.addItem(disabled("Update available (\(newVersion))"))
            } else {
                menu.addItem(action("Update available (\(newVersion))", #selector(installUpdate)))
            }
        }
        let auto = action("Install updates automatically", #selector(toggleAutoUpdate))
        auto.state = autoUpdate ? .on : .off
        menu.addItem(auto)
        let login = LoginItem.current
        let loginItem = action("Open at login", #selector(toggleLoginItem))
        loginItem.state = login == .on ? .on : .off
        menu.addItem(loginItem)
        if login == .needsApproval {
            menu.addItem(action("Allow in Login Items settings…", #selector(openLoginItems)))
        }
        menu.addItem(action("Quit menu", #selector(quit)))
    }

    /// No enrolment state on disk yet: the companion is installed but has
    /// never been paired, which is expected right after setup.
    func notPaired() -> Bool {
        let state = (home as NSString).appendingPathComponent(".local/share/souls-house-companion/state.json")
        return !FileManager.default.fileExists(atPath: state)
    }

    @objc func pairThisMac() {
        if pairWindow == nil {
            pairWindow = PairWindow(companion: companion) { [weak self] in
                self?.build()
                self?.refresh()
            }
        }
        pairWindow?.show()
    }
    @objc func toggleLoginItem() {
        installNote = LoginItem.set(LoginItem.current != .on)
        build()
    }
    @objc func openLoginItems() { SMAppService.openSystemSettingsLoginItems() }

    func disabled(_ title: String) -> NSMenuItem {
        let i = NSMenuItem(title: title, action: nil, keyEquivalent: "")
        i.isEnabled = false
        return i
    }

    func action(_ title: String, _ selector: Selector) -> NSMenuItem {
        let i = NSMenuItem(title: title, action: selector, keyEquivalent: "")
        i.target = self
        return i
    }

    /// Changes run one at a time, in the order asked for.
    func change(_ label: String, _ args: [String]) {
        inProgress = label
        failedAction = nil
        build()
        coordinator.change({ runCLI(companion, args, timeout: 40).succeeded }) { ok in
            DispatchQueue.main.async {
                if !self.coordinator.busy { self.inProgress = nil }
                if !ok { self.failedAction = label.lowercased() }
                self.build()
                self.refresh()
            }
        }
    }

    @objc func on15() { change("Turn on for 15 minutes", ["desktop", "on", "--minutes", "15"]) }
    @objc func on60() { change("Turn on for 1 hour", ["desktop", "on", "--minutes", "60"]) }
    @objc func onUntilOff() { change("Turn on until turned off", ["desktop", "on", "--until-off"]) }
    @objc func turnOff() { change("Turn off", ["desktop", "off"]) }
    @objc func togglePause() {
        guard hold == nil else { return }
        let resume = snapshot.paused == true
        change(resume ? "Resume companion" : "Pause companion", [resume ? "resume" : "pause"])
    }
    @objc func requestAccessibility() { change("Ask for Accessibility", ["accessibility", "--request"]) }
    @objc func toggleBrowser() {
        let allow = snapshot.browserEnabled != true
        change(allow ? "Allow Chrome" : "Stop allowing Chrome", ["browser", allow ? "on" : "off"])
    }

    @objc func addToChrome() {
        let fallbackDir = (home as NSString).appendingPathComponent(".local/share/souls-house-companion/chrome-extension")
        DispatchQueue.global(qos: .userInitiated).async {
            var extDir = fallbackDir
            let res = runCLI(companion, ["browser", "install-host"], timeout: 10)
            if res.succeeded,
               let obj = (try? JSONSerialization.jsonObject(with: res.output)) as? [String: Any],
               let dir = obj["extension_dir"] as? String, !dir.isEmpty {
                extDir = dir
            }
            DispatchQueue.main.async {
                NSPasteboard.general.clearContents()
                NSPasteboard.general.setString(extDir, forType: .string)
                NSWorkspace.shared.selectFile(extDir, inFileViewerRootedAtPath: "")
                NSApp.activate(ignoringOtherApps: true)
                let alert = NSAlert()
                alert.messageText = "Add souls.house to Chrome"
                alert.informativeText = """
                    The extension folder is selected in Finder and its path has been copied to your clipboard:
                    \(extDir)

                    1. Open chrome://extensions in Chrome and turn on Developer mode (top right)
                    2. Drag the chrome-extension folder from Finder onto the chrome://extensions page
                    3. Or click "Load unpacked", press ⌘⇧G, and paste the copied path
                    """
                alert.addButton(withTitle: "Done")
                alert.runModal()
            }
        }
    }

    /// Asked here, at the Mac. It covers folders as well as commands, which
    /// is why it isn't part of the run-commands question.
    @objc func includeLaterResidents() {
        NSApp.activate(ignoringOtherApps: true)
        let alert = NSAlert()
        alert.messageText = "Include residents added after this Mac was paired?"
        alert.informativeText = """
            They can then be given what this Mac allows everyone it was paired with: the same \
            folders, and commands if those are on here. This also covers anyone you add in future.

            You still choose what each resident may do on your Computers page.
            """
        alert.addButton(withTitle: "Include them")
        alert.addButton(withTitle: "Cancel")
        guard alert.runModal() == .alertFirstButtonReturn else { return }
        change("Include later residents", ["later-residents", "on"])
    }

    @objc func toggleRunCommands() {
        guard hold == nil else { return }
        let allow = snapshot.executeAccepted != true
        if allow && !confirmRunCommands() { return }
        runLifecycle(allow ? "Allowing commands" : "Turning commands off", allow: allow) { run in
            setExecuteLifecycle(allow: allow, run: run)
        }
    }

    @objc func resolveByTurningOff() {
        guard let current = hold else { return }
        runLifecycle("Turning commands off", allow: false) { run in resolveHold(current, turnOff: true, run: run) }
    }

    @objc func resolveByChecking() {
        guard let current = hold else { return }
        runLifecycle("Checking", allow: true) { run in resolveHold(current, turnOff: false, run: run) }
    }

    /// Runs one run-commands change, then waits for a fresh status read
    /// before the switch or the pause item can be used again.
    func runLifecycle(_ label: String, allow: Bool, _ body: @escaping (([String]) -> CLIResult) -> LifecycleChange) {
        inProgress = label
        failedAction = nil
        lifecycleNote = nil
        build()
        var outcome = LifecycleChange.couldNotRead
        coordinator.change({
            outcome = body { runCLI(companion, $0, timeout: 40) }
            return outcome == .done
        }) { _ in
            DispatchQueue.main.async {
                if !self.coordinator.busy { self.inProgress = nil }
                self.hold = outcome.hold
                self.lifecycleNote = lifecycleMessage(outcome, allow: allow)
                self.awaitingRead = true
                self.build()
                self.refresh()
            }
        }
    }

    /// Asked here, at the Mac, every time it is turned on. Nothing a
    /// resident can send reaches this dialog.
    func confirmRunCommands() -> Bool {
        NSApp.activate(ignoringOtherApps: true)
        let alert = NSAlert()
        alert.messageText = "Let residents run commands on this Mac?"
        alert.informativeText = """
            Residents paired to this Mac whom you have given Run commands on your Computers \
            page will be able to run commands on this Mac as you, with your user's access. \
            This includes residents added later if you've turned that option on.

            Turning this on replaces any narrower local command settings for the residents \
            paired now; the Computers page still decides who can use that access.

            macOS can't guarantee that every process a command starts is stopped afterwards. \
            You can turn this off here at any time.
            """
        alert.addButton(withTitle: "Allow commands")
        alert.addButton(withTitle: "Cancel")
        return alert.runModal() == .alertFirstButtonReturn
    }

    @objc func openAccessibility() { NSWorkspace.shared.open(accessibilityPane) }
    @objc func quit() { NSApp.terminate(nil) }
}

// For release.yml: does the app at this path pass the check an update must pass?
if CommandLine.arguments.count == 3, CommandLine.arguments[1] == "--check-release" {
    exit(isSignedRelease(CommandLine.arguments[2], run: { runCLI($0, $1, timeout: 60) }) ? 0 : 1)
}

let app = NSApplication.shared
app.setActivationPolicy(.accessory)
if mustBeInApplications() { exit(0) }
if mustLeaveEarlierSetup() { exit(0) }
if install.needsFirstInstall && !confirmFirstInstall() { exit(0) }
let controller = Menu()
app.run()
