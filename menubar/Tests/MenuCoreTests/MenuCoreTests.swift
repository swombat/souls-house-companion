import XCTest
@testable import MenuCore

final class MenuCoreTests: XCTestCase {
    var dir: URL!

    override func setUpWithError() throws {
        dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    }

    func script(_ name: String, _ body: String) throws -> String {
        let url = dir.appendingPathComponent(name)
        try ("#!/bin/sh\n" + body).write(to: url, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: url.path)
        return url.path
    }

    func testSilentChildTimesOutOnTime() throws {
        let start = Date()
        let r = runCLI(try script("silent", "sleep 5"), [], timeout: 0.2)
        XCTAssertEqual(r.outcome, .timedOut)
        XCTAssertLessThan(Date().timeIntervalSince(start), 1.5)
    }

    func testTermResistantChildIsKilled() throws {
        let start = Date()
        let r = runCLI(try script("stubborn", "trap '' TERM; sleep 5"), [], timeout: 0.2, grace: 0.3)
        XCTAssertEqual(r.outcome, .timedOut)
        XCTAssertLessThan(Date().timeIntervalSince(start), 2)
    }

    func testInheritedStdoutDoesNotHoldTheCall() throws {
        let start = Date()
        let r = runCLI(try script("orphan", "(sleep 5; echo late) & echo now"), [], timeout: 3, grace: 0.3)
        XCTAssertEqual(r.outcome, .exited(0))
        XCTAssertLessThan(Date().timeIntervalSince(start), 1.5)
    }

    func testOutputIsCappedOnEveryPath() throws {
        let r = runCLI(try script("big", "head -c 2097152 /dev/zero"), [], timeout: 5, cap: 1 << 20)
        XCTAssertEqual(r.output.count, 1 << 20)
        XCTAssertTrue(r.truncated)
        XCTAssertFalse(r.succeeded)
    }

    func testUnreadableStatusIsUnknownNotOff() throws {
        let clock = DateFormatter()
        let failed = CLIResult(outcome: .exited(1), output: Data(), truncated: false)
        let ok = CLIResult(outcome: .exited(0), output: Data(#"{"paused":false,"accessibility":{"trusted":true}}"#.utf8), truncated: false)
        XCTAssertEqual(makeSnapshot(status: ok, desktop: failed, clock: clock).desktop, .unknown)
        let garbage = CLIResult(outcome: .exited(0), output: Data("{".utf8), truncated: false)
        XCTAssertEqual(makeSnapshot(status: ok, desktop: garbage, clock: clock).desktop, .unknown)
        let off = CLIResult(outcome: .exited(0), output: Data(#"{"on":false,"reason":"switch_off"}"#.utf8), truncated: false)
        let s = makeSnapshot(status: failed, desktop: off, clock: clock)
        XCTAssertEqual(s.desktop, .off)
        XCTAssertNil(s.trusted)  // a failed status read keeps no stale trust
        XCTAssertNil(s.paused)
        XCTAssertFalse(s.companionReachable)
    }

    func testChangesRunInIntentOrder() throws {
        let state = dir.appendingPathComponent("switch").path
        let cli = try script("cli", "case \"$1\" in on) sleep 0.5; echo on > \"\(state)\";; off) echo off > \"\(state)\";; esac")
        let c = Coordinator()
        let done = expectation(description: "both")
        done.expectedFulfillmentCount = 2
        c.change({ runCLI(cli, ["on"], timeout: 5).succeeded }) { _ in done.fulfill() }
        c.change({ runCLI(cli, ["off"], timeout: 5).succeeded }) { _ in done.fulfill() }
        wait(for: [done], timeout: 5)
        XCTAssertEqual(try String(contentsOfFile: state, encoding: .utf8), "off\n")
    }

    func testStaleObservationIsDropped() {
        let c = Coordinator()
        let before = c.beginObservation()
        let done = expectation(description: "change")
        c.change({ true }) { _ in done.fulfill() }
        wait(for: [done], timeout: 2)
        XCTAssertFalse(c.isCurrent(before))
        XCTAssertTrue(c.isCurrent(c.beginObservation()))
    }

    // A stand-in companion for the run-commands switch: it records every call
    // and answers status from its own state, the way the real CLI does.
    final class FakeCompanion {
        var paused: Bool?
        var accepted = ""
        /// Each listed resident's own permission, as `ceiling.residents`.
        var residents: [Bool]
        let contract = "darwin-process-group-preview-v1"
        var failPause = false, failChange = false, failResume = false, failStatusAfterChange = false, failStatus = false
        var calls: [[String]] = []
        private var changed = false

        init(paused: Bool?, accepted: String = "", residents: [Bool]? = nil) {
            self.paused = paused
            self.accepted = accepted
            self.residents = residents ?? [!accepted.isEmpty, !accepted.isEmpty]
        }

        func result(_ ok: Bool, _ json: [String: Any]? = nil) -> CLIResult {
            let data = json.flatMap { try? JSONSerialization.data(withJSONObject: $0) } ?? Data()
            return CLIResult(outcome: .exited(ok ? 0 : 1), output: data, truncated: false)
        }

        func run(_ args: [String]) -> CLIResult {
            calls.append(args)
            switch args.first {
            case "status":
                if failStatus || (changed && failStatusAfterChange) { return result(false) }
                var st: [String: Any] = ["execute_lifecycle": contract, "accepted_execute_lifecycle": accepted,
                                         "ceiling": ["residents": residents.map { ["id": "r", "execute": $0] }]]
                if let paused { st["paused"] = paused }
                return result(true, st)
            case "pause":
                if failPause { return result(false) }
                paused = true; return result(true)
            case "resume":
                if failResume { return result(false) }
                paused = false; return result(true)
            case "execute-lifecycle":
                changed = true
                if failChange { return result(false) }
                accepted = args.contains("--revoke") ? "" : args[2]
                if args.contains("--paired-residents") { residents = residents.map { _ in !accepted.isEmpty } }
                return result(true)
            default:
                return result(false)
            }
        }
    }

    func testAllowPausesAcceptsTheReportedContractAndResumes() {
        let f = FakeCompanion(paused: false)
        XCTAssertEqual(setExecuteLifecycle(allow: true, run: f.run), .done)
        XCTAssertEqual(f.calls.map { $0.first! }, ["status", "pause", "execute-lifecycle", "status", "resume"])
        XCTAssertEqual(f.calls[2], ["execute-lifecycle", "--accept-contract", f.contract, "--paired-residents"])
        XCTAssertEqual(f.accepted, f.contract)
        XCTAssertEqual(f.paused, false)
    }

    func testAnExistingPauseIsKept() {
        let f = FakeCompanion(paused: true)
        XCTAssertEqual(setExecuteLifecycle(allow: true, run: f.run), .done)
        XCTAssertFalse(f.calls.contains(["resume"]))
        XCTAssertFalse(f.calls.contains(["pause"]))
        XCTAssertEqual(f.paused, true)
        // Unknown pause state is treated as paused, never resumed.
        let g = FakeCompanion(paused: nil)
        XCTAssertEqual(setExecuteLifecycle(allow: true, run: g.run), .done)
        XCTAssertFalse(g.calls.contains(["resume"]))
    }

    func testRevokeThatCannotBeConfirmedDoesNotResume() {
        let f = FakeCompanion(paused: false, accepted: "darwin-process-group-preview-v1")
        f.failChange = true
        XCTAssertEqual(setExecuteLifecycle(allow: false, run: f.run), .revokeUnconfirmed(resumeOwed: true))
        XCTAssertFalse(f.calls.contains(["resume"]))
        XCTAssertEqual(f.paused, true)
        // An unreadable status after the revoke is not a confirmation either.
        let g = FakeCompanion(paused: false, accepted: "darwin-process-group-preview-v1")
        g.failStatusAfterChange = true
        XCTAssertEqual(setExecuteLifecycle(allow: false, run: g.run), .revokeUnconfirmed(resumeOwed: true))
        XCTAssertFalse(g.calls.contains(["resume"]))
    }

    func testRevokeConfirmedResumes() {
        let f = FakeCompanion(paused: false, accepted: "darwin-process-group-preview-v1")
        XCTAssertEqual(setExecuteLifecycle(allow: false, run: f.run), .done)
        XCTAssertEqual(f.calls[2], ["execute-lifecycle", "--revoke", "--paired-residents"])
        XCTAssertEqual(f.accepted, "")
        XCTAssertEqual(f.paused, false)
    }

    func testResumeFailureIsReportedWithTheChange() {
        let f = FakeCompanion(paused: false)
        f.failResume = true
        XCTAssertEqual(setExecuteLifecycle(allow: true, run: f.run), .changedButPaused)
        XCTAssertEqual(lifecycleMessage(.changedButPaused, allow: true), "Commands allowed, but the companion is paused")
        let g = FakeCompanion(paused: false)
        g.failResume = true; g.failChange = true
        XCTAssertEqual(setExecuteLifecycle(allow: true, run: g.run), .notChangedAndPaused)
    }

    func testNothingChangesWhenPauseFailsOrStatusIsUnreadable() {
        let f = FakeCompanion(paused: false)
        f.failPause = true
        XCTAssertEqual(setExecuteLifecycle(allow: true, run: f.run), .couldNotPause)
        XCTAssertFalse(f.calls.contains { $0.first == "execute-lifecycle" })
        let unreadable = setExecuteLifecycle(allow: true) { _ in CLIResult(outcome: .exited(1), output: Data(), truncated: false) }
        XCTAssertEqual(unreadable, .couldNotRead)
    }

    func testFailedAcceptResumesIntoTheOldState() {
        let f = FakeCompanion(paused: false)
        f.failChange = true
        XCTAssertEqual(setExecuteLifecycle(allow: true, run: f.run), .notChanged)
        XCTAssertEqual(f.paused, false)
        XCTAssertEqual(f.accepted, "")
    }

    func testAcceptWithAnUnreadableReadBackStaysPausedAndSaysSo() {
        let f = FakeCompanion(paused: false)
        f.failStatusAfterChange = true
        let outcome = setExecuteLifecycle(allow: true, run: f.run)
        XCTAssertEqual(outcome, .acceptUnverified(resumeOwed: true))
        XCTAssertFalse(f.calls.contains(["resume"]))
        XCTAssertEqual(f.paused, true)
        XCTAssertEqual(f.accepted, f.contract) // it did change; nobody could see it
        XCTAssertNil(lifecycleMessage(outcome, allow: true)) // never "nothing changed"
        XCTAssertEqual(outcome.hold, .acceptUnverified(resumeOwed: true))
        // Already paused by the owner: still unverified, and no resume owed.
        let g = FakeCompanion(paused: true)
        g.failStatusAfterChange = true
        XCTAssertEqual(setExecuteLifecycle(allow: true, run: g.run), .acceptUnverified(resumeOwed: false))
    }

    func testHeldRevokeOffersOnlyTheRetryNeverResume() {
        let items = lifecycleMenuItems(executeAccepted: true, refusals: nil, paused: true, busy: false, awaitingRead: false,
                                       hold: .revokeUnconfirmed(resumeOwed: true), note: nil)
        XCTAssertEqual(items, [.note(LifecycleHold.revokeUnconfirmed(resumeOwed: true).message), .tryTurnOffAgain])
        XCTAssertFalse(items.contains(.pauseOrResume(resume: true)))
        XCTAssertFalse(items.contains { if case .runCommands = $0 { return true } else { return false } })
    }

    func testHeldAcceptOffersCheckOrTurnOffNeverResume() {
        let items = lifecycleMenuItems(executeAccepted: nil, refusals: nil, paused: true, busy: false, awaitingRead: false,
                                       hold: .acceptUnverified(resumeOwed: true), note: nil)
        XCTAssertEqual(items, [.note(LifecycleHold.acceptUnverified(resumeOwed: true).message), .checkAgain, .turnOffInstead])
        // While a resolving action runs, nothing is clickable.
        let busy = lifecycleMenuItems(executeAccepted: nil, refusals: nil, paused: true, busy: true, awaitingRead: false,
                                      hold: .acceptUnverified(resumeOwed: true), note: nil)
        XCTAssertEqual(busy.count, 1)
    }

    func testRetryingTheRevokeResolvesTheHoldAndResumesOnlyWhenConfirmed() {
        // State left by a failed revoke: paused by the menu, still accepted.
        let f = FakeCompanion(paused: true, accepted: "darwin-process-group-preview-v1")
        f.failChange = true
        let again = resolveHold(.revokeUnconfirmed(resumeOwed: true), turnOff: true, run: f.run)
        XCTAssertEqual(again, .revokeUnconfirmed(resumeOwed: true))
        XCTAssertFalse(f.calls.contains(["resume"]))
        XCTAssertEqual(f.paused, true)
        f.failChange = false
        XCTAssertEqual(resolveHold(.revokeUnconfirmed(resumeOwed: true), turnOff: true, run: f.run), .done)
        XCTAssertEqual(f.accepted, "")
        XCTAssertEqual(f.paused, false)
        // No resume owed (the owner had paused it): stays paused.
        let g = FakeCompanion(paused: true, accepted: "darwin-process-group-preview-v1")
        XCTAssertEqual(resolveHold(.revokeUnconfirmed(resumeOwed: false), turnOff: true, run: g.run), .done)
        XCTAssertEqual(g.paused, true)
    }

    func testAnInconclusiveRetryKeepsTheHoldThroughALaterHealthyRefresh() {
        // The first revoke failed: paused by the menu, permission still on.
        let f = FakeCompanion(paused: true, accepted: "darwin-process-group-preview-v1")
        var hold: LifecycleHold? = .revokeUnconfirmed(resumeOwed: true)
        // "Try again" cannot even read its opening status.
        f.failStatus = true
        hold = resolveHold(hold!, turnOff: true, run: f.run).hold
        XCTAssertEqual(hold, .revokeUnconfirmed(resumeOwed: true))
        XCTAssertFalse(f.calls.contains { $0.first != "status" }) // no pause, revoke or resume attempted
        // A failing pause is just as inconclusive.
        f.failStatus = false; f.paused = false; f.failPause = true
        hold = resolveHold(hold!, turnOff: true, run: f.run).hold
        XCTAssertEqual(hold, .revokeUnconfirmed(resumeOwed: true))
        f.failPause = false; f.paused = true
        // Status is healthy again and still shows the old permission: the menu
        // offers only the retry, never a plain Resume.
        let items = lifecycleMenuItems(executeAccepted: true, refusals: nil, paused: true, busy: false, awaitingRead: false,
                                       hold: hold, note: nil)
        XCTAssertEqual(items, [.note(LifecycleHold.revokeUnconfirmed(resumeOwed: true).message), .tryTurnOffAgain])
        XCTAssertEqual(f.accepted, f.contract)
        // Only a confirmed revoke ends the hold, and then it resumes.
        let outcome = resolveHold(hold!, turnOff: true, run: f.run)
        XCTAssertEqual(outcome, .done)
        XCTAssertNil(outcome.hold)
        XCTAssertEqual(f.accepted, "")
        XCTAssertEqual(f.paused, false)
        // The same holds for "Turn commands off instead" and "Check again".
        let g = FakeCompanion(paused: true)
        g.failStatus = true
        XCTAssertEqual(resolveHold(.acceptUnverified(resumeOwed: true), turnOff: true, run: g.run),
                       .acceptUnverified(resumeOwed: true))
        XCTAssertEqual(resolveHold(.acceptUnverified(resumeOwed: false), turnOff: false, run: g.run),
                       .acceptUnverified(resumeOwed: false))
        XCTAssertFalse(g.calls.contains(["resume"]))
    }

    func testCheckAgainResumesOnlyOnAReadableStatus() {
        let f = FakeCompanion(paused: true, accepted: "darwin-process-group-preview-v1")
        f.failStatusAfterChange = true
        _ = f.run(["execute-lifecycle", "--accept-contract", f.contract, "--paired-residents"]) // status now unreadable
        XCTAssertEqual(resolveHold(.acceptUnverified(resumeOwed: true), turnOff: false, run: f.run),
                       .acceptUnverified(resumeOwed: true))
        XCTAssertFalse(f.calls.contains(["resume"]))
        f.failStatusAfterChange = false
        XCTAssertEqual(resolveHold(.acceptUnverified(resumeOwed: true), turnOff: false, run: f.run), .done)
        XCTAssertEqual(f.paused, false)
        // Readable and not accepted: resolved as "nothing changed", resumed.
        let g = FakeCompanion(paused: true)
        XCTAssertEqual(resolveHold(.acceptUnverified(resumeOwed: true), turnOff: false, run: g.run), .notChanged)
        XCTAssertEqual(g.paused, false)
        // Turning off instead runs the confirmed revoke.
        let h = FakeCompanion(paused: true, accepted: "darwin-process-group-preview-v1")
        XCTAssertEqual(resolveHold(.acceptUnverified(resumeOwed: true), turnOff: true, run: h.run), .done)
        XCTAssertEqual(h.accepted, "")
    }

    func testResumeFailureAfterAConfirmedRevokeOffersResume() {
        let f = FakeCompanion(paused: false, accepted: "darwin-process-group-preview-v1")
        f.failResume = true
        let outcome = setExecuteLifecycle(allow: false, run: f.run)
        XCTAssertEqual(outcome, .changedButPaused)
        XCTAssertNil(outcome.hold)
        let items = lifecycleMenuItems(executeAccepted: false, refusals: nil, paused: true, busy: false, awaitingRead: false,
                                       hold: outcome.hold, note: lifecycleMessage(outcome, allow: false))
        XCTAssertEqual(items, [.runCommands(checked: false, partly: false, enabled: true),
                               .note("Commands off, but the companion is paused"),
                               .pauseOrResume(resume: true)])
    }

    func testTheOldSnapshotDrivesNothingUntilAFreshRead() {
        let items = lifecycleMenuItems(executeAccepted: false, refusals: nil, paused: false, busy: false, awaitingRead: true,
                                       hold: nil, note: nil)
        XCTAssertEqual(items, [.runCommands(checked: false, partly: false, enabled: false)])
    }

    func testASwitchThatIsOnSaysWhoItStillRefuses() {
        func items(_ refused: Int, _ total: Int, accepted: Bool = true, busy: Bool = false) -> [LifecycleMenuItem] {
            lifecycleMenuItems(executeAccepted: accepted, refusals: CommandRefusals(refused: refused, total: total),
                               paused: nil, busy: busy, awaitingRead: false, hold: nil, note: nil)
        }
        XCTAssertEqual(items(3, 3), [.runCommands(checked: true, partly: true, enabled: true),
                                     .note("On, but none of the 3 residents here can use it yet"), .allowEveryone])
        XCTAssertEqual(items(1, 3)[1], .note("On, but 1 of the 3 residents here can't use it"))
        XCTAssertEqual(items(1, 1)[1], .note("On, but the resident here still can't use it"))
        // Nobody refused, or the switch is off: just the switch.
        XCTAssertEqual(items(0, 3), [.runCommands(checked: true, partly: false, enabled: true)])
        XCTAssertEqual(items(3, 3, accepted: false), [.runCommands(checked: false, partly: false, enabled: true)])
        // Nothing to click while a change runs.
        XCTAssertEqual(items(3, 3, busy: true), [.runCommands(checked: true, partly: true, enabled: false)])
    }

    func testAllowingEveryoneWhenTheSwitchIsAlreadyOn() {
        let on = "darwin-process-group-preview-v1"
        let f = FakeCompanion(paused: false, accepted: on, residents: [false, false, true])
        XCTAssertEqual(setExecuteLifecycle(allow: true, run: f.run), .done)
        XCTAssertEqual(f.residents, [true, true, true])
        XCTAssertEqual(f.paused, false)
        // The contract was accepted before, so it can't be what confirms this.
        let g = FakeCompanion(paused: false, accepted: on, residents: [false, true])
        g.failChange = true
        XCTAssertEqual(setExecuteLifecycle(allow: true, run: g.run), .notChanged)
        XCTAssertEqual(g.paused, false)
        let h = FakeCompanion(paused: true, accepted: on, residents: [false])
        XCTAssertEqual(resolveHold(.acceptUnverified(resumeOwed: true), turnOff: false, run: h.run), .notChanged)
    }

    func testRefusalsAreReadFromTheCompanionsOwnList() {
        let failed = CLIResult(outcome: .exited(1), output: Data(), truncated: false)
        func refusals(_ json: String) -> CommandRefusals? {
            let status = CLIResult(outcome: .exited(0), output: Data(json.utf8), truncated: false)
            return makeSnapshot(status: status, desktop: failed, clock: DateFormatter()).commandRefusals
        }
        XCTAssertEqual(refusals(#"{"ceiling":{"residents":[{"id":"a","execute":true},{"id":"b","execute":false}]}}"#),
                       CommandRefusals(refused: 1, total: 2))
        XCTAssertEqual(refusals(#"{"ceiling":{"residents":null}}"#), CommandRefusals(refused: 0, total: 0))
        XCTAssertNil(refusals(#"{"paused":false}"#))
    }

    func testHoldSurvivesARestart() {
        for h: LifecycleHold in [.revokeUnconfirmed(resumeOwed: true), .revokeUnconfirmed(resumeOwed: false),
                                 .acceptUnverified(resumeOwed: true), .acceptUnverified(resumeOwed: false)] {
            XCTAssertEqual(LifecycleHold(stored: h.stored), h)
        }
        XCTAssertNil(LifecycleHold(stored: "anything else"))
    }


    func testSnapshotReadsTheOptInOnlyWhenStatusSaysSo() {
        let clock = DateFormatter()
        let failed = CLIResult(outcome: .exited(1), output: Data(), truncated: false)
        func status(_ json: String) -> CLIResult { CLIResult(outcome: .exited(0), output: Data(json.utf8), truncated: false) }
        XCTAssertEqual(makeSnapshot(status: status(#"{"execute_lifecycle":"c","accepted_execute_lifecycle":"c"}"#), desktop: failed, clock: clock).executeAccepted, true)
        XCTAssertEqual(makeSnapshot(status: status(#"{"execute_lifecycle":"c","accepted_execute_lifecycle":""}"#), desktop: failed, clock: clock).executeAccepted, false)
        XCTAssertEqual(makeSnapshot(status: status(#"{"execute_lifecycle":"c2","accepted_execute_lifecycle":"c1"}"#), desktop: failed, clock: clock).executeAccepted, false)
        XCTAssertNil(makeSnapshot(status: status(#"{"paused":false}"#), desktop: failed, clock: clock).executeAccepted)
        XCTAssertNil(makeSnapshot(status: failed, desktop: failed, clock: clock).executeAccepted)
    }
}
