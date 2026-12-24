import Foundation

/// How the app replaces itself with a newer release. The bundled companion
/// finds and downloads it (checking SHA256SUMS); nothing is swapped in until
/// Apple's signature and notarisation on the app inside have been checked
/// here. Opening the new app then updates the installed companion, as it does
/// after a download by hand.

/// Only a release signed by Swombat Limited's Developer ID counts, whoever
/// served the download. release.yml runs this same check on every release.
let releaseTeam = "UH4844U2S3"

func requirement(identifier: String, notarized: Bool) -> String {
    "=anchor apple generic and certificate 1[field.1.2.840.113635.100.6.2.6] exists"
        + " and certificate leaf[field.1.2.840.113635.100.6.1.13] exists"
        + " and certificate leaf[subject.OU] = \"\(releaseTeam)\""
        + " and identifier \"\(identifier)\"" + (notarized ? " and notarized" : "")
}

/// Whether the app at `path` is a release of ours: signed as itself, intact,
/// notarised, and carrying our signed companion.
public func isSignedRelease(_ path: String, run: (String, [String]) -> CLIResult) -> Bool {
    let inner = path + "/Contents/MacOS/souls-house-companion"
    guard !isSymlink(path), !isSymlink(inner) else { return false }
    return run("/usr/bin/codesign", ["--verify", "--strict", "--deep", "--check-notarization",
                                     "-R" + requirement(identifier: "house.souls.menu", notarized: true),
                                     path]).succeeded
        && run("/usr/bin/codesign", ["--verify", "--strict",
                                     "-R" + requirement(identifier: "house.souls.companion", notarized: false),
                                     inner]).succeeded
}

public enum UpdateCheck: Equatable {
    case newer(String)
    /// Nothing newer, or this app isn't a release itself (a build by hand is
    /// never replaced).
    case upToDate
    /// Offline, or GitHub wouldn't say: ask again soon.
    case noAnswer
}

/// Reads `update --check --json`.
public func availableUpdate(_ check: CLIResult) -> UpdateCheck {
    guard check.succeeded, let o = object(check.output),
          let current = o["current"] as? String, let latest = o["latest"] as? String else { return .noAnswer }
    return isUpgrade(from: current, to: latest) ? .newer(latest) : .upToDate
}

/// A release that has been downloaded and checked, waiting to be swapped in.
public struct StagedUpdate: Equatable {
    public let version: String
    public let app: String
}

public enum StageOutcome: Equatable {
    case ready(StagedUpdate)
    case failed(String)
}

/// Downloads the newest release into `work` and checks it. Changes nothing
/// that is installed, and interrupts nothing.
public func stageUpdate(for app: String, current: String, work: String,
                        run: (String, [String]) -> CLIResult) -> StageOutcome {
    let download = run(app + "/Contents/MacOS/souls-house-companion", ["update", "--download", work])
    guard download.succeeded, let o = object(download.output),
          let version = o["version"] as? String, let zip = o["path"] as? String else {
        return .failed("Couldn't download the update")
    }
    guard isUpgrade(from: current, to: version) else { return .failed("The download isn't newer than this version") }
    let unpacked = (work as NSString).appendingPathComponent("unpacked")
    guard run("/usr/bin/ditto", ["-x", "-k", zip, unpacked]).succeeded else {
        return .failed("Couldn't unpack the update")
    }
    // The zip isn't trusted yet: a link in the folder above the app would put
    // everything from here on outside our private directory.
    let folder = "\(unpacked)/souls-house-companion-\(version)-darwin-arm64"
    let new = folder + "/souls.house.app"
    guard !isSymlink(unpacked), !isSymlink(folder) else { return .failed("Couldn't unpack the update") }
    guard isSignedRelease(new, run: run) else {
        return .failed("The update's Apple signature didn't check out, so it wasn't installed")
    }
    // The version is inside the signature, so an old release can't pose as a new one.
    guard appVersion(new) == version, versionOf(new + "/Contents/MacOS/souls-house-companion", run) == version else {
        return .failed("The update isn't the version it says it is, so it wasn't installed")
    }
    return .ready(StagedUpdate(version: version, app: new))
}

public enum SwapOutcome: Equatable {
    case swapped
    /// Not now; the staged copy is still good.
    case postponed
    case failed(String)
}

/// Exchanges the staged app with `app` in one step, so there is always a whole
/// app at that path; the old one ends up where the staged one was. The staged
/// copy may have waited a while, so its signature is checked again first. That
/// can take a minute, so `stillWanted` is asked after it, with only the rename
/// left to do. Anything but `.swapped` leaves `app` as it was.
public func swapIn(_ staged: StagedUpdate, for app: String,
                   run: (String, [String]) -> CLIResult,
                   stillWanted: () -> Bool,
                   swap: (String, String) -> Bool = swapPaths) -> SwapOutcome {
    guard isSignedRelease(staged.app, run: run), appVersion(staged.app) == staged.version else {
        return .failed("The update's Apple signature didn't check out, so it wasn't installed")
    }
    guard stillWanted() else { return .postponed }
    return swap(staged.app, app) ? .swapped : .failed("Couldn't replace souls.house in Applications")
}

/// Waits for the companion to say that no operation is running, before it is
/// restarted into its new version. No answer is not a quiet answer. Gives up
/// after `limit` seconds: operations last minutes at most, but an unbroken run
/// of them, or a companion that never answers, must not keep the old version
/// going.
public func waitUntilQuiet(limit: TimeInterval = 1800,
                           now: () -> TimeInterval = { ProcessInfo.processInfo.systemUptime },
                           pause: () -> Void = { Thread.sleep(forTimeInterval: 2) },
                           busy: () -> Bool?) {
    let start = now()
    while busy() != false, now() - start < limit { pause() }
}

public func appVersion(_ app: String) -> String? {
    guard let data = FileManager.default.contents(atPath: app + "/Contents/Info.plist"),
          let plist = try? PropertyListSerialization.propertyList(from: data, format: nil) as? [String: Any]
    else { return nil }
    return plist["CFBundleShortVersionString"] as? String
}

/// Exchanges two paths on one volume atomically.
public func swapPaths(_ a: String, _ b: String) -> Bool {
    #if os(macOS)
    return renamex_np(a, b, UInt32(RENAME_SWAP)) == 0
    #else
    return false
    #endif
}

/// Whether an automatic update may be swapped in now. That restarts the
/// companion, so it waits while a resident is doing something on this Mac,
/// while the owner is in the middle of something here, and for a timed
/// desktop session to end. Desktop control left on for good doesn't hold it
/// back: the switch survives the restart. Asked with a fresh snapshot at the
/// last moment, not when the download started.
public func mayUpdateNow(_ snapshot: Snapshot, ownerBusy: Bool) -> Bool {
    guard !ownerBusy, snapshot.busy == false else { return false }
    switch snapshot.desktop {
    case .off, .on(_, untilOff: true): return true
    case .on, .unknown: return false
    }
}

/// When to look for a release, and how long to leave one that failed.
public struct UpdateSchedule {
    public static let interval: TimeInterval = 12 * 3600
    /// Opening the menu looks again when the last look is older than this.
    public static let onOpen: TimeInterval = 3600
    /// After a look that got no answer, as at a login before the Wi-Fi is up.
    public static let retry: TimeInterval = 15 * 60

    var lastCheck: Date?
    var unanswered = false
    var lastAttempt: (version: String, at: Date)?

    public init() {}

    public mutating func shouldCheck(now: Date, menuOpened: Bool = false) -> Bool {
        let wait = unanswered ? Self.retry : menuOpened ? Self.onOpen : Self.interval
        if let lastCheck, abs(now.timeIntervalSince(lastCheck)) < wait { return false }
        lastCheck = now
        unanswered = false
        return true
    }

    public mutating func gotNoAnswer() { unanswered = true }

    /// True once per version per interval, so a failing update isn't
    /// downloaded over and over.
    public mutating func shouldAttempt(_ version: String, now: Date) -> Bool {
        if let last = lastAttempt, last.version == version, abs(now.timeIntervalSince(last.at)) < Self.interval {
            return false
        }
        lastAttempt = (version, now)
        return true
    }
}
