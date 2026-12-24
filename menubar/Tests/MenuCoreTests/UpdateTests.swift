import XCTest
@testable import MenuCore

final class UpdateTests: XCTestCase {
    var dir: URL!
    var app: String { dir.appendingPathComponent("souls.house.app").path }
    var work: String { dir.appendingPathComponent("work").path }
    var calls: [String] = []
    /// What the fake tools answer. Each test breaks one of them.
    var downloads = "v0.8.0"
    var carries = "v0.8.0"
    var plistSays = "v0.8.0"
    var fails: String?

    override func setUpWithError() throws {
        dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(atPath: work, withIntermediateDirectories: true)
        try makeApp(app, version: "v0.7.4")
    }

    override func tearDownWithError() throws { try FileManager.default.removeItem(at: dir) }

    func makeApp(_ path: String, version: String) throws {
        try FileManager.default.createDirectory(atPath: path + "/Contents/MacOS", withIntermediateDirectories: true)
        try """
            <?xml version="1.0" encoding="UTF-8"?>
            <plist version="1.0"><dict><key>CFBundleShortVersionString</key><string>\(version)</string></dict></plist>
            """.write(toFile: path + "/Contents/Info.plist", atomically: true, encoding: .utf8)
    }

    func ok(_ text: String = "") -> CLIResult {
        CLIResult(outcome: .exited(0), output: Data(text.utf8), truncated: false)
    }

    func run(_ path: String, _ args: [String]) -> CLIResult {
        let tool = (path as NSString).lastPathComponent
        calls.append(([tool] + args).joined(separator: " "))
        if let fails, calls.last!.contains(fails) {
            return CLIResult(outcome: .exited(1), output: Data(), truncated: false)
        }
        if args.first == "update" { return ok("{\"version\":\"\(downloads)\",\"path\":\"\(work)/a.zip\"}") }
        if args.first == "version" { return ok(carries + "\n") }
        if tool == "ditto" {
            try? makeApp("\(args[3])/souls-house-companion-\(downloads)-darwin-arm64/souls.house.app", version: plistSays)
        }
        return ok()
    }

    /// Stands in for the rename, which only macOS has.
    func swap(_ a: String, _ b: String) -> Bool {
        let fm = FileManager.default, aside = a + ".aside"
        return (try? fm.moveItem(atPath: a, toPath: aside)) != nil
            && (try? fm.moveItem(atPath: b, toPath: a)) != nil
            && (try? fm.moveItem(atPath: aside, toPath: b)) != nil
    }

    func stage() -> StageOutcome { stageUpdate(for: app, current: "v0.7.4", work: work, run: run) }

    func testStagesThenSwaps() {
        guard case let .ready(staged) = stage() else { return XCTFail("not staged") }
        XCTAssertEqual(staged.version, "v0.8.0")
        XCTAssertEqual(appVersion(app), "v0.7.4", "staging changes nothing installed")
        // The signature was checked on the new app before anything of it ran.
        let signed = calls.firstIndex { $0.contains("identifier \"house.souls.menu\" and notarized") && $0.contains("--check-notarization") }
        let ran = calls.firstIndex { $0.hasSuffix(" version") }
        XCTAssertNotNil(signed)
        XCTAssertLessThan(signed!, ran!)
        XCTAssertTrue(calls.contains { $0.contains("identifier \"house.souls.companion\"") })

        XCTAssertEqual(swapIn(staged, for: app, run: run, stillWanted: { true }, swap: swap), .swapped)
        XCTAssertEqual(appVersion(app), "v0.8.0")
        XCTAssertEqual(appVersion(staged.app), "v0.7.4", "the old app is where the new one was")
    }

    func testABadDownloadIsNeverStaged() {
        let breakages: [(String, () -> Void)] = [
            ("download", { self.fails = "update --download" }),
            ("unpacking", { self.fails = "ditto" }),
            ("the app's signature", { self.fails = "house.souls.menu" }),
            ("the companion's signature", { self.fails = "identifier \"house.souls.companion\"" }),
            ("an older release", { self.downloads = "v0.7.3" }),
            ("the same release", { self.downloads = "v0.7.4" }),
            ("an old signed app offered as new", { self.plistSays = "v0.7.0" }),
            ("an old companion inside", { self.carries = "v0.7.0" }),
        ]
        for (what, breakIt) in breakages {
            fails = nil; downloads = "v0.8.0"; carries = "v0.8.0"; plistSays = "v0.8.0"
            try? FileManager.default.removeItem(atPath: work + "/unpacked")
            breakIt()
            guard case .failed = stage() else { XCTFail("accepted: \(what)"); return }
        }
    }

    /// A staged copy can wait for hours, so it is checked again at the swap.
    func testAStagedCopyThatChangedIsRefused() throws {
        guard case let .ready(staged) = stage() else { return XCTFail("not staged") }
        fails = "house.souls.menu"
        assertFailed(swapIn(staged, for: app, run: run, stillWanted: { true }, swap: swap))
        fails = nil
        try makeApp(staged.app, version: "v0.7.9")
        assertFailed(swapIn(staged, for: app, run: run, stillWanted: { true }, swap: swap))
        XCTAssertEqual(appVersion(app), "v0.7.4")
    }

    func testAFailedSwapIsReported() {
        guard case let .ready(staged) = stage() else { return XCTFail("not staged") }
        assertFailed(swapIn(staged, for: app, run: run, stillWanted: { true }, swap: { _, _ in false }))
        XCTAssertEqual(appVersion(app), "v0.7.4")
    }

    func assertFailed(_ outcome: SwapOutcome, line: UInt = #line) {
        guard case .failed = outcome else { return XCTFail("\(outcome)", line: line) }
    }

    /// The owner unticks the option during the last signature check.
    func testAChangeOfMindDuringTheLastCheckStopsTheSwap() {
        guard case let .ready(staged) = stage() else { return XCTFail("not staged") }
        var wanted = true
        let outcome = swapIn(staged, for: app, run: { path, args in
            if args.contains(where: { $0.contains("house.souls.companion\"") }) { wanted = false }
            return self.run(path, args)
        }, stillWanted: { wanted }, swap: swap)
        XCTAssertEqual(outcome, .postponed)
        XCTAssertEqual(appVersion(app), "v0.7.4")
        XCTAssertEqual(swapIn(staged, for: app, run: run, stillWanted: { true }, swap: swap), .swapped,
                       "the staged copy is still good later")
    }

    func testALinkInTheZipIsRefused() throws {
        let outside = dir.appendingPathComponent("outside").path
        try makeApp(outside + "/souls.house.app", version: "v0.8.0")
        let outcome = stageUpdate(for: app, current: "v0.7.4", work: work) { path, args in
            guard path.hasSuffix("ditto") else { return self.run(path, args) }
            try? FileManager.default.createDirectory(atPath: args[3], withIntermediateDirectories: true)
            try? FileManager.default.createSymbolicLink(
                atPath: args[3] + "/souls-house-companion-v0.8.0-darwin-arm64", withDestinationPath: outside)
            return self.ok()
        }
        XCTAssertEqual(outcome, .failed("Couldn't unpack the update"))
    }

    func testTheRestartWaitsForAnExplicitQuietAnswer() {
        var answers: [Bool?] = [true, nil, true, false, true], pauses = 0
        waitUntilQuiet(now: { 0 }, pause: { pauses += 1 }) { answers.removeFirst() }
        XCTAssertEqual(pauses, 3, "an unreadable status is not a quiet one")
        XCTAssertEqual(answers, [true], "stopped at the first quiet answer")
    }

    func testTheRestartGivesUpByTheClock() {
        // Each look takes 8 seconds, as a status that times out does.
        var time: TimeInterval = 100, looks = 0
        waitUntilQuiet(limit: 60, now: { time }, pause: { time += 2 }) { time += 8; looks += 1; return nil }
        XCTAssertEqual(looks, 7)
    }

    #if os(macOS)
    func testSwapPathsExchangesDirectories() throws {
        let a = dir.appendingPathComponent("a").path, b = dir.appendingPathComponent("b").path
        try makeApp(a, version: "v1.0.0")
        try makeApp(b, version: "v2.0.0")
        XCTAssertTrue(swapPaths(a, b))
        XCTAssertEqual(appVersion(a), "v2.0.0")
        XCTAssertEqual(appVersion(b), "v1.0.0")
        XCTAssertFalse(swapPaths(a, b + "-missing"))
        XCTAssertEqual(appVersion(a), "v2.0.0")
    }

    /// The real codesign, so a mistake in the requirement's syntax can't look
    /// like a refusal: an ad-hoc app meets its own identifier but not ours.
    func testTheRequirementParsesAndRefusesAnAdHocApp() throws {
        let probe = dir.appendingPathComponent("probe").path
        try FileManager.default.copyItem(atPath: "/usr/bin/true", toPath: probe)
        let codesign = "/usr/bin/codesign"
        XCTAssertTrue(runCLI(codesign, ["--force", "--sign", "-", "--identifier", "house.souls.menu", probe], timeout: 30).succeeded)
        XCTAssertTrue(runCLI(codesign, ["--verify", "-R=identifier \"house.souls.menu\"", probe], timeout: 30).succeeded)
        for notarized in [true, false] {
            let text = requirement(identifier: "house.souls.menu", notarized: notarized)
            // csreq compiles a requirement without judging any code by it.
            XCTAssertTrue(runCLI("/usr/bin/csreq", ["-r" + text, "-t"], timeout: 30).succeeded, text)
            XCTAssertFalse(runCLI(codesign, ["--verify", "-R" + text, probe], timeout: 30).succeeded)
        }
    }
    #endif

    func testOnlyANewerReleaseIsOffered() {
        func check(_ current: String, _ latest: String) -> UpdateCheck {
            availableUpdate(ok("{\"current\":\"\(current)\",\"latest\":\"\(latest)\",\"update_available\":true}"))
        }
        XCTAssertEqual(check("v0.7.4", "v0.8.0"), .newer("v0.8.0"))
        XCTAssertEqual(check("v0.8.0", "v0.8.0"), .upToDate)
        XCTAssertEqual(check("v0.9.0", "v0.8.0"), .upToDate)
        XCTAssertEqual(check("dev-1234567", "v0.8.0"), .upToDate, "a build by hand is left alone")
        XCTAssertEqual(availableUpdate(CLIResult(outcome: .exited(1), output: Data(), truncated: false)), .noAnswer)
        XCTAssertEqual(availableUpdate(ok("nonsense")), .noAnswer)
    }

    func testAutomaticUpdatesWaitForAQuietMoment() {
        var s = Snapshot()
        s.desktop = .off
        XCTAssertFalse(mayUpdateNow(s, ownerBusy: false), "not known to be quiet")
        s.busy = true
        XCTAssertFalse(mayUpdateNow(s, ownerBusy: false))
        s.busy = false
        XCTAssertTrue(mayUpdateNow(s, ownerBusy: false))
        XCTAssertFalse(mayUpdateNow(s, ownerBusy: true))
        s.desktop = .on(until: Date(), untilOff: false)
        XCTAssertFalse(mayUpdateNow(s, ownerBusy: false))
        s.desktop = .on(until: nil, untilOff: true)
        XCTAssertTrue(mayUpdateNow(s, ownerBusy: false), "left on for good must not block updates for good")
        s.desktop = .unknown
        XCTAssertFalse(mayUpdateNow(s, ownerBusy: false))
    }

    func testBusyIsReadFromStatus() {
        let off = ok("{\"on\":false}")
        XCTAssertEqual(makeSnapshot(status: ok("{\"busy\":true}"), desktop: off, clock: DateFormatter()).busy, true)
        XCTAssertNil(makeSnapshot(status: ok("{}"), desktop: off, clock: DateFormatter()).busy)
    }

    func testSchedule() {
        var s = UpdateSchedule()
        let t = Date(timeIntervalSince1970: 1_800_000_000)
        XCTAssertTrue(s.shouldCheck(now: t))
        XCTAssertFalse(s.shouldCheck(now: t + 2 * 3600))
        XCTAssertTrue(s.shouldCheck(now: t + 2 * 3600, menuOpened: true))
        XCTAssertFalse(s.shouldCheck(now: t + 2 * 3600 + 60, menuOpened: true))
        XCTAssertTrue(s.shouldCheck(now: t + 15 * 3600))
        s.gotNoAnswer()
        XCTAssertFalse(s.shouldCheck(now: t + 15 * 3600 + 60, menuOpened: true))
        XCTAssertTrue(s.shouldCheck(now: t + 15 * 3600 + 15 * 60), "no answer is asked again soon")
        XCTAssertFalse(s.shouldCheck(now: t + 15 * 3600 + 45 * 60), "an answer ends that")
        XCTAssertTrue(s.shouldAttempt("v0.8.0", now: t))
        XCTAssertFalse(s.shouldAttempt("v0.8.0", now: t + 3600), "a failed update isn't downloaded over and over")
        XCTAssertTrue(s.shouldAttempt("v0.8.1", now: t + 3600))
        XCTAssertTrue(s.shouldAttempt("v0.8.1", now: t + 14 * 3600))
    }
}
