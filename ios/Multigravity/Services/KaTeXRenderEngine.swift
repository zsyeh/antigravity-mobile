import CryptoKit
import Foundation
import SwiftUI
import UIKit
import WebKit

/// Rendered KaTeX formula bitmap and typographic layout metrics.
public struct RenderedMathFormula: @unchecked Sendable {
    public let image: UIImage
    public let width: CGFloat
    public let height: CGFloat
    /// Distance in logical points from the bottom of `image` to the math text baseline.
    public let baselineFromBottom: CGFloat
    /// True when the formula carries no explicit `\color` directive and can be tinted with `.template`.
    public let isMonochrome: Bool
}

private final class RenderedMathCacheEntry: NSObject {
    let formula: RenderedMathFormula?
    init(_ formula: RenderedMathFormula?) {
        self.formula = formula
    }
}

/// Lightweight on-disk cache for rendered KaTeX formula bitmaps + typographic metrics so
/// re-entering LaTeX-heavy conversations or relaunching the app hydrates formulas in <2ms
/// without waking WKWebView.
private final class KaTeXDiskCache: @unchecked Sendable {
    static let shared = KaTeXDiskCache()

    private static let magic: UInt32 = 0x4B545831 // "KTX1"
    private static let headerSize = 24
    private static let maxDiskFiles = 900
    private static let pruneTargetFiles = 650

    private let directoryURL: URL?
    private let writeQueue = DispatchQueue(label: "com.multigravity.katex.diskcache", qos: .utility)
    private let lock = NSLock()
    private var writesSinceLastPrune = 0

    private init() {
        if let caches = FileManager.default.urls(for: .cachesDirectory, in: .userDomainMask).first {
            let dir = caches.appendingPathComponent("KaTeXFormulaCacheV1", isDirectory: true)
            try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
            self.directoryURL = dir
        } else {
            self.directoryURL = nil
        }
    }

    private func fileURL(for key: String) -> URL? {
        guard let dir = directoryURL else { return nil }
        let digest = SHA256.hash(data: Data(key.utf8))
        var hex = ""
        hex.reserveCapacity(64)
        for byte in digest {
            hex.append(Self.hexChars[Int(byte >> 4)])
            hex.append(Self.hexChars[Int(byte & 0x0F)])
        }
        return dir.appendingPathComponent("\(hex).ktx", isDirectory: false)
    }

    private static let hexChars: [Character] = Array("0123456789abcdef")

    func load(key: String) -> RenderedMathFormula? {
        guard let url = fileURL(for: key),
              let data = try? Data(contentsOf: url),
              data.count > Self.headerSize else {
            return nil
        }

        var magic: UInt32 = 0
        var width: Float32 = 0
        var height: Float32 = 0
        var baseline: Float32 = 0
        var scale: Float32 = 0
        var flags: UInt32 = 0

        data.withUnsafeBytes { raw in
            guard raw.count >= Self.headerSize else { return }
            magic = raw.loadUnaligned(fromByteOffset: 0, as: UInt32.self).littleEndian
            width = Float32(bitPattern: raw.loadUnaligned(fromByteOffset: 4, as: UInt32.self).littleEndian)
            height = Float32(bitPattern: raw.loadUnaligned(fromByteOffset: 8, as: UInt32.self).littleEndian)
            baseline = Float32(bitPattern: raw.loadUnaligned(fromByteOffset: 12, as: UInt32.self).littleEndian)
            scale = Float32(bitPattern: raw.loadUnaligned(fromByteOffset: 16, as: UInt32.self).littleEndian)
            flags = raw.loadUnaligned(fromByteOffset: 20, as: UInt32.self).littleEndian
        }

        guard magic == Self.magic, width > 0.5, height > 0.5, scale > 0.5 else {
            return nil
        }

        let pngData = data.subdata(in: Self.headerSize..<data.count)
        guard let decoded = UIImage(data: pngData), let cg = decoded.cgImage else {
            return nil
        }
        let isMonochrome = (flags & 1) != 0
        let renderingMode: UIImage.RenderingMode = isMonochrome ? .alwaysTemplate : .alwaysOriginal
        let finalImg = UIImage(cgImage: cg, scale: CGFloat(scale), orientation: .up).withRenderingMode(renderingMode)

        return RenderedMathFormula(
            image: finalImg,
            width: CGFloat(width),
            height: CGFloat(height),
            baselineFromBottom: CGFloat(baseline),
            isMonochrome: isMonochrome
        )
    }

    func save(key: String, formula: RenderedMathFormula) {
        guard let url = fileURL(for: key) else { return }
        writeQueue.async { [weak self] in
            guard let self, let pngData = formula.image.pngData(), !pngData.isEmpty else { return }
            var payload = Data(capacity: Self.headerSize + pngData.count)
            var m = Self.magic.littleEndian
            var w = Float32(formula.width).bitPattern.littleEndian
            var h = Float32(formula.height).bitPattern.littleEndian
            var b = Float32(formula.baselineFromBottom).bitPattern.littleEndian
            var s = Float32(max(formula.image.scale, 1.0)).bitPattern.littleEndian
            var f = UInt32(formula.isMonochrome ? 1 : 0).littleEndian

            withUnsafeBytes(of: &m) { payload.append(contentsOf: $0) }
            withUnsafeBytes(of: &w) { payload.append(contentsOf: $0) }
            withUnsafeBytes(of: &h) { payload.append(contentsOf: $0) }
            withUnsafeBytes(of: &b) { payload.append(contentsOf: $0) }
            withUnsafeBytes(of: &s) { payload.append(contentsOf: $0) }
            withUnsafeBytes(of: &f) { payload.append(contentsOf: $0) }
            payload.append(pngData)

            try? payload.write(to: url, options: .atomic)
            self.pruneIfNeeded()
        }
    }

    private func pruneIfNeeded() {
        lock.lock()
        writesSinceLastPrune += 1
        let shouldCheck = writesSinceLastPrune >= 80
        if shouldCheck { writesSinceLastPrune = 0 }
        lock.unlock()
        guard shouldCheck, let dir = directoryURL else { return }

        let fm = FileManager.default
        guard let files = try? fm.contentsOfDirectory(
            at: dir,
            includingPropertiesForKeys: [.contentModificationDateKey],
            options: [.skipsHiddenFiles]
        ), files.count > Self.maxDiskFiles else {
            return
        }

        let sorted = files.sorted { a, b in
            let da = (try? a.resourceValues(forKeys: [.contentModificationDateKey]).contentModificationDate) ?? .distantPast
            let db = (try? b.resourceValues(forKeys: [.contentModificationDateKey]).contentModificationDate) ?? .distantPast
            return da < db
        }
        let dropCount = max(0, sorted.count - Self.pruneTargetFiles)
        for url in sorted.prefix(dropCount) {
            try? fm.removeItem(at: url)
        }
    }
}

/// Global singleton offscreen KaTeX renderer backed by a single lazily-created WKWebView.
/// Produces transparent Retina UIImages cached in memory + disk, using batched atlas snapshots
/// and off-main-thread alpha extraction so LaTeX-heavy chats render smoothly at 120fps.
@MainActor
public final class KaTeXRenderEngine: NSObject, WKNavigationDelegate {
    public static let shared = KaTeXRenderEngine()

    private static let maxBatchSize = 14
    private static let batchCoalesceNanoseconds: UInt64 = 10_000_000 // 10ms coalesce window

    nonisolated(unsafe) private let cache: NSCache<NSString, RenderedMathCacheEntry> = {
        let c = NSCache<NSString, RenderedMathCacheEntry>()
        c.countLimit = 1200
        c.totalCostLimit = 48 * 1024 * 1024
        return c
    }()

    private var webView: WKWebView?
    private var hostContainer: UIView?
    private var isPageLoaded = false
    private var pageReadyWaiters: [CheckedContinuation<Bool, Never>] = []
    private var inFlightWaiters: [String: [UUID: CheckedContinuation<RenderedMathFormula?, Never>]] = [:]
    private var pendingQueue: [RenderJob] = []
    private var isProcessingQueue = false
    private var memoryWarningObserver: NSObjectProtocol?

    private struct RenderJob {
        let cacheKey: String
        let latex: String
        let displayMode: Bool
        let fontSize: CGFloat
        let textColorHex: String
        let isMonochrome: Bool
    }

    private struct BatchItemRect: Sendable {
        let index: Int
        let left: CGFloat
        let top: CGFloat
        let width: CGFloat
        let height: CGFloat
        let baselineFromBottom: CGFloat
    }

    private override init() {
        super.init()
        memoryWarningObserver = NotificationCenter.default.addObserver(
            forName: UIApplication.didReceiveMemoryWarningNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor in
                self?.cache.removeAllObjects()
            }
        }
    }

    nonisolated public static func cacheKey(latex: String, displayMode: Bool, fontSize: CGFloat, isDark: Bool) -> String {
        let normalizedLatex = latex.trimmingCharacters(in: .whitespacesAndNewlines)
        let bucketFont = (fontSize * 2).rounded() / 2
        let monochrome = !MathSymbolProcessor.hasExplicitColor(normalizedLatex)
        let themeTag = monochrome ? "M" : (isDark ? "D" : "L")
        let modeTag = displayMode ? "B" : "I"
        return "\(modeTag)|\(themeTag)|\(bucketFont)|\(normalizedLatex)"
    }

    nonisolated private func makeCacheKey(latex: String, displayMode: Bool, fontSize: CGFloat, isDark: Bool) -> (key: String, isMonochrome: Bool, colorHex: String) {
        let normalizedLatex = latex.trimmingCharacters(in: .whitespacesAndNewlines)
        let monochrome = !MathSymbolProcessor.hasExplicitColor(normalizedLatex)
        let colorHex = monochrome ? "#000000" : (isDark ? "#F2F2F7" : "#1C1C1E")
        let key = Self.cacheKey(latex: normalizedLatex, displayMode: displayMode, fontSize: fontSize, isDark: isDark)
        return (key, monochrome, colorHex)
    }

    nonisolated private static func cacheCost(for formula: RenderedMathFormula?) -> Int {
        guard let cg = formula?.image.cgImage else { return 256 }
        return max(256, cg.bytesPerRow * cg.height)
    }

    private func storeInMemoryCache(_ formula: RenderedMathFormula?, key: String) {
        cache.setObject(
            RenderedMathCacheEntry(formula),
            forKey: key as NSString,
            cost: Self.cacheCost(for: formula)
        )
    }

    /// Synchronous thread-safe cache lookup so previously rendered formulas paint on the first frame with zero flicker.
    nonisolated public func cached(latex: String, displayMode: Bool, fontSize: CGFloat, isDark: Bool) -> RenderedMathFormula? {
        let info = makeCacheKey(latex: latex, displayMode: displayMode, fontSize: fontSize, isDark: isDark)
        return cache.object(forKey: info.key as NSString)?.formula
    }

    /// Renders LaTeX using the offline bundled KaTeX engine (with memory + disk caching and batched
    /// WebView snapshots), returning nil on syntax error or cancellation so callers can cleanly
    /// fall back to Unicode typography.
    public func render(latex: String, displayMode: Bool, fontSize: CGFloat, isDark: Bool) async -> RenderedMathFormula? {
        let normalizedLatex = latex.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !normalizedLatex.isEmpty else { return nil }

        let info = makeCacheKey(latex: normalizedLatex, displayMode: displayMode, fontSize: fontSize, isDark: isDark)
        if let entry = cache.object(forKey: info.key as NSString) {
            return entry.formula
        }

        // Fast async disk cache lookup off @MainActor before touching WKWebView.
        let diskHit: RenderedMathFormula? = await Task.detached(priority: .userInitiated) {
            KaTeXDiskCache.shared.load(key: info.key)
        }.value
        if let diskHit {
            storeInMemoryCache(diskHit, key: info.key)
            return diskHit
        }
        guard !Task.isCancelled else { return nil }

        if let entry = cache.object(forKey: info.key as NSString) {
            return entry.formula
        }

        let waiterID = UUID()
        return await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                if Task.isCancelled {
                    continuation.resume(returning: nil)
                    return
                }
                if let entry = cache.object(forKey: info.key as NSString) {
                    continuation.resume(returning: entry.formula)
                    return
                }
                if inFlightWaiters[info.key] != nil {
                    inFlightWaiters[info.key]?[waiterID] = continuation
                    return
                }
                inFlightWaiters[info.key] = [waiterID: continuation]
                pendingQueue.append(RenderJob(
                    cacheKey: info.key,
                    latex: normalizedLatex,
                    displayMode: displayMode,
                    fontSize: (fontSize * 2).rounded() / 2,
                    textColorHex: info.colorHex,
                    isMonochrome: info.isMonochrome
                ))
                processNextIfNeeded()
            }
        } onCancel: {
            Task { @MainActor [weak self] in
                self?.cancelWaiter(cacheKey: info.key, waiterID: waiterID)
            }
        }
    }

    private func cancelWaiter(cacheKey: String, waiterID: UUID) {
        guard var waiters = inFlightWaiters[cacheKey] else { return }
        guard let continuation = waiters.removeValue(forKey: waiterID) else { return }
        if waiters.isEmpty {
            inFlightWaiters.removeValue(forKey: cacheKey)
            pendingQueue.removeAll { $0.cacheKey == cacheKey }
        } else {
            inFlightWaiters[cacheKey] = waiters
        }
        continuation.resume(returning: nil)
    }

    private func completeJob(cacheKey: String, result: RenderedMathFormula?) {
        storeInMemoryCache(result, key: cacheKey)
        if let result {
            KaTeXDiskCache.shared.save(key: cacheKey, formula: result)
        }
        let waiters = inFlightWaiters.removeValue(forKey: cacheKey) ?? [:]
        for continuation in waiters.values {
            continuation.resume(returning: result)
        }
    }

    private func processNextIfNeeded() {
        guard !isProcessingQueue else { return }
        guard !pendingQueue.isEmpty else { return }
        isProcessingQueue = true

        Task { @MainActor [weak self] in
            guard let self else { return }
            while !self.pendingQueue.isEmpty {
                // Brief coalesce window lets simultaneously appearing formulas in a message or
                // viewport batch together into a single WKWebView snapshot.
                if self.pendingQueue.count < Self.maxBatchSize {
                    try? await Task.sleep(nanoseconds: Self.batchCoalesceNanoseconds)
                }

                // Drop any jobs whose callers scrolled offscreen / cancelled.
                self.pendingQueue.removeAll { self.inFlightWaiters[$0.cacheKey]?.isEmpty ?? true }
                guard !self.pendingQueue.isEmpty else { break }

                // Pop from tail (LIFO) so currently visible / newly scrolled-to formulas render first.
                let newest = self.pendingQueue.removeLast()
                if !newest.isMonochrome {
                    let result = await self.executeSingleJob(newest)
                    self.completeJob(cacheKey: newest.cacheKey, result: result)
                    continue
                }

                var batch: [RenderJob] = [newest]
                var estimatedHeight: CGFloat = newest.displayMode ? 110 : 44
                while batch.count < Self.maxBatchSize,
                      estimatedHeight < 1350,
                      let nextIdx = self.pendingQueue.lastIndex(where: { $0.isMonochrome }) {
                    let candidate = self.pendingQueue.remove(at: nextIdx)
                    guard !(self.inFlightWaiters[candidate.cacheKey]?.isEmpty ?? true) else { continue }
                    batch.append(candidate)
                    estimatedHeight += candidate.displayMode ? 110 : 44
                }

                if batch.count == 1 {
                    let job = batch[0]
                    let result = await self.executeSingleJob(job)
                    self.completeJob(cacheKey: job.cacheKey, result: result)
                } else {
                    await self.executeMonochromeBatch(batch)
                }
            }
            self.isProcessingQueue = false
        }
    }

    private func ensureWebViewReady() async -> WKWebView? {
        if let existing = webView {
            attachToHostWindowIfNeeded(existing)
            if isPageLoaded { return existing }
            let ok = await withCheckedContinuation { continuation in
                pageReadyWaiters.append(continuation)
            }
            return ok ? existing : nil
        }

        guard let baseURL = Self.katexBundleDirectoryURL() else {
            return nil
        }

        let config = WKWebViewConfiguration()
        config.suppressesIncrementalRendering = false
        let initialFrame = CGRect(x: 0, y: 0, width: 1200, height: 1200)
        let wv = WKWebView(frame: initialFrame, configuration: config)
        wv.navigationDelegate = self
        wv.isOpaque = true
        wv.backgroundColor = .white
        wv.scrollView.isOpaque = true
        wv.scrollView.backgroundColor = .white
        wv.scrollView.isScrollEnabled = false
        wv.scrollView.contentInsetAdjustmentBehavior = .never
        wv.scrollView.automaticallyAdjustsScrollIndicatorInsets = false
        wv.scrollView.contentInset = .zero
        if #available(iOS 26.0, *) {
            wv.scrollView.topEdgeEffect.isHidden = true
            wv.scrollView.bottomEdgeEffect.isHidden = true
            wv.scrollView.leftEdgeEffect.isHidden = true
            wv.scrollView.rightEdgeEffect.isHidden = true
        }
        wv.isUserInteractionEnabled = false
        wv.accessibilityElementsHidden = true
        wv.alpha = 1.0

        // Place behind the opaque root view inside window bounds so WebKit actively rasterizes
        // every tile at full alpha=1.0 without ever appearing on screen or receiving touches.
        let container = UIView(frame: initialFrame)
        container.clipsToBounds = true
        container.isUserInteractionEnabled = false
        container.accessibilityElementsHidden = true
        container.backgroundColor = .white
        container.addSubview(wv)

        self.webView = wv
        self.hostContainer = container
        attachToHostWindowIfNeeded(wv)
        wv.loadHTMLString(Self.rendererHTML, baseURL: baseURL)

        let ok = await withCheckedContinuation { continuation in
            pageReadyWaiters.append(continuation)
        }
        return ok ? wv : nil
    }

    private func attachToHostWindowIfNeeded(_ wv: WKWebView) {
        guard let container = hostContainer else { return }
        if container.superview != nil { return }
        guard let window = UIApplication.shared.connectedScenes
            .compactMap({ $0 as? UIWindowScene })
            .flatMap({ $0.windows })
            .first(where: { $0.isKeyWindow })
            ?? UIApplication.shared.connectedScenes
                .compactMap({ $0 as? UIWindowScene })
                .flatMap({ $0.windows })
                .first else {
            return
        }
        window.insertSubview(container, at: 0)
    }

    private func executeMonochromeBatch(_ jobs: [RenderJob]) async {
        guard let wv = await ensureWebViewReady() else {
            for job in jobs { completeJob(cacheKey: job.cacheKey, result: nil) }
            return
        }
        attachToHostWindowIfNeeded(wv)

        let payload: [[String: Any]] = jobs.map { job in
            [
                "latex": job.latex,
                "displayMode": job.displayMode,
                "fontSizePx": Double(job.fontSize)
            ]
        }

        let rawResponse: Any?
        do {
            rawResponse = try await wv.callAsyncJavaScript(
                "return await window.renderBatch(items);",
                arguments: ["items": payload],
                in: nil,
                contentWorld: .page
            )
        } catch {
            // Fallback individually if batch JS threw
            for job in jobs {
                let res = await executeSingleJob(job)
                completeJob(cacheKey: job.cacheKey, result: res)
            }
            return
        }

        guard let dict = rawResponse as? [String: Any],
              let ok = dict["ok"] as? Bool, ok,
              let stageWNum = dict["stageWidth"] as? Double,
              let stageHNum = dict["stageHeight"] as? Double,
              let resultsArr = dict["results"] as? [[String: Any]],
              stageWNum > 1, stageHNum > 1 else {
            for job in jobs {
                let res = await executeSingleJob(job)
                completeJob(cacheKey: job.cacheKey, result: res)
            }
            return
        }

        let snapW = min(CGFloat(ceil(stageWNum)), 2400)
        let snapH = min(CGFloat(ceil(stageHNum)), 2800)
        let requiredW = max(1200, snapW + 32)
        let requiredH = max(1200, snapH + 32)
        if wv.frame.width < requiredW || wv.frame.height < requiredH {
            wv.frame = CGRect(x: 0, y: 0, width: requiredW, height: requiredH)
            hostContainer?.frame = CGRect(x: 0, y: 0, width: requiredW, height: requiredH)
            wv.layoutIfNeeded()
            try? await Task.sleep(nanoseconds: 16_000_000)
        }
        wv.scrollView.contentOffset = .zero

        var rects: [BatchItemRect] = []
        var syntaxFailedIndices = Set<Int>()
        var overflowIndices = Set<Int>()

        for entry in resultsArr {
            guard let idx = entry["index"] as? Int, idx >= 0, idx < jobs.count else { continue }
            guard let itemOk = entry["ok"] as? Bool, itemOk,
                  let left = entry["left"] as? Double,
                  let top = entry["top"] as? Double,
                  let w = entry["width"] as? Double,
                  let h = entry["height"] as? Double,
                  w > 1, h > 1 else {
                syntaxFailedIndices.insert(idx)
                continue
            }
            let rLeft = max(0, CGFloat(left))
            let rTop = max(0, CGFloat(top))
            let rW = CGFloat(ceil(w))
            let rH = CGFloat(ceil(h))
            if rLeft + rW > snapW + 1 || rTop + rH > snapH + 1 {
                overflowIndices.insert(idx)
                continue
            }
            let baseline = CGFloat((entry["baselineFromBottom"] as? Double) ?? 0)
            rects.append(BatchItemRect(
                index: idx,
                left: rLeft,
                top: rTop,
                width: rW,
                height: rH,
                baselineFromBottom: max(0, min(baseline, rH))
            ))
        }

        let snapConfig = WKSnapshotConfiguration()
        snapConfig.rect = CGRect(x: 0, y: 0, width: snapW, height: snapH)
        snapConfig.snapshotWidth = NSNumber(value: Double(snapW))
        snapConfig.afterScreenUpdates = true

        var extracted: [Int: RenderedMathFormula] = [:]
        if !rects.isEmpty, let atlasSnap = try? await wv.takeSnapshot(configuration: snapConfig) {
            let rectsSnapshot = rects
            extracted = await Task.detached(priority: .userInitiated) {
                Self.extractBatchTemplateMasks(
                    fromAtlasImage: atlasSnap,
                    logicalAtlasSize: CGSize(width: snapW, height: snapH),
                    items: rectsSnapshot
                )
            }.value
        }

        for idx in jobs.indices {
            let job = jobs[idx]
            if let formula = extracted[idx] {
                completeJob(cacheKey: job.cacheKey, result: formula)
            } else if syntaxFailedIndices.contains(idx) {
                completeJob(cacheKey: job.cacheKey, result: nil)
            } else if overflowIndices.contains(idx) || !(inFlightWaiters[job.cacheKey]?.isEmpty ?? true) {
                // Retry single item if it overflowed the batch atlas or had blank rasterization
                let retry = await executeSingleJob(job)
                completeJob(cacheKey: job.cacheKey, result: retry)
            } else {
                completeJob(cacheKey: job.cacheKey, result: nil)
            }
        }
    }

    private func executeSingleJob(_ job: RenderJob) async -> RenderedMathFormula? {
        guard let wv = await ensureWebViewReady() else { return nil }
        attachToHostWindowIfNeeded(wv)

        let js = """
        return await window.renderFormula(latex, displayMode, fontSizePx, textColorHex, bgHex);
        """
        let args: [String: Any] = [
            "latex": job.latex,
            "displayMode": job.displayMode,
            "fontSizePx": Double(job.fontSize),
            "textColorHex": job.textColorHex,
            "bgHex": "#FFFFFF"
        ]

        let rawResponse: Any?
        do {
            rawResponse = try await wv.callAsyncJavaScript(js, arguments: args, in: nil, contentWorld: .page)
        } catch {
            return nil
        }

        guard let dict = rawResponse as? [String: Any],
              let ok = dict["ok"] as? Bool, ok,
              let widthNum = dict["width"] as? Double,
              let heightNum = dict["height"] as? Double,
              widthNum > 1, heightNum > 1 else {
            return nil
        }

        let originX = CGFloat((dict["left"] as? Double) ?? 0)
        let originY = CGFloat((dict["top"] as? Double) ?? 0)
        let baselineNum = (dict["baselineFromBottom"] as? Double) ?? 0
        let targetWidth = min(CGFloat(ceil(widthNum)), 2400)
        let targetHeight = min(CGFloat(ceil(heightNum)), 1600)

        let requiredW = max(1200, originX + targetWidth + 32)
        let requiredH = max(1200, originY + targetHeight + 32)
        if wv.frame.width < requiredW || wv.frame.height < requiredH {
            wv.frame = CGRect(x: 0, y: 0, width: requiredW, height: requiredH)
            hostContainer?.frame = CGRect(x: 0, y: 0, width: requiredW, height: requiredH)
            wv.layoutIfNeeded()
            try? await Task.sleep(nanoseconds: 16_000_000)
        }
        wv.scrollView.contentOffset = .zero

        let snapConfig = WKSnapshotConfiguration()
        snapConfig.rect = CGRect(x: max(0, originX), y: max(0, originY), width: targetWidth, height: targetHeight)
        snapConfig.snapshotWidth = NSNumber(value: Double(targetWidth))
        snapConfig.afterScreenUpdates = true

        guard let whiteSnap = try? await wv.takeSnapshot(configuration: snapConfig) else {
            return nil
        }

        let finalImage: UIImage
        if job.isMonochrome {
            let masked = await Task.detached(priority: .userInitiated) {
                Self.extractTemplateAlphaMask(fromWhiteBgImage: whiteSnap)
            }.value
            if let masked {
                finalImage = masked
            } else {
                try? await Task.sleep(nanoseconds: 60_000_000)
                guard let retrySnap = try? await wv.takeSnapshot(configuration: snapConfig) else {
                    return nil
                }
                let maskedRetry = await Task.detached(priority: .userInitiated) {
                    Self.extractTemplateAlphaMask(fromWhiteBgImage: retrySnap)
                }.value
                guard let maskedRetry else { return nil }
                finalImage = maskedRetry
            }
        } else {
            // Exact two-matte alpha extraction for colored formulas (\color / \textcolor)
            wv.backgroundColor = .black
            wv.scrollView.backgroundColor = .black
            let blackArgs: [String: Any] = ["bgHex": "#000000"]
            _ = try? await wv.callAsyncJavaScript("return await window.setStageBg(bgHex);", arguments: blackArgs, in: nil, contentWorld: .page)
            let blackSnap = try? await wv.takeSnapshot(configuration: snapConfig)
            wv.backgroundColor = .white
            wv.scrollView.backgroundColor = .white
            if let blackSnap {
                let exact = await Task.detached(priority: .userInitiated) {
                    Self.extractColoredTransparentImage(whiteBg: whiteSnap, blackBg: blackSnap)
                }.value
                finalImage = exact ?? whiteSnap.withRenderingMode(.alwaysOriginal)
            } else {
                finalImage = whiteSnap.withRenderingMode(.alwaysOriginal)
            }
        }

        return RenderedMathFormula(
            image: finalImage,
            width: targetWidth,
            height: targetHeight,
            baselineFromBottom: CGFloat(max(0, min(baselineNum, Double(targetHeight)))),
            isMonochrome: job.isMonochrome
        )
    }

    // MARK: - Lossless Alpha Extraction (Off-Main-Thread)

    /// Extracts all monochrome formulas from a single batched atlas snapshot with ONE CGContext draw
    /// and raw-pointer RGBA luma-to-alpha conversion off the main thread.
    nonisolated private static func extractBatchTemplateMasks(
        fromAtlasImage atlas: UIImage,
        logicalAtlasSize: CGSize,
        items: [BatchItemRect]
    ) -> [Int: RenderedMathFormula] {
        guard let cg = atlas.cgImage else { return [:] }
        let atlasW = cg.width
        let atlasH = cg.height
        guard atlasW > 0, atlasH > 0, logicalAtlasSize.width > 0, logicalAtlasSize.height > 0 else { return [:] }

        let atlasBytesPerRow = atlasW * 4
        var atlasBuf = [UInt8](repeating: 255, count: atlasH * atlasBytesPerRow)
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        let bitmapInfo = CGImageAlphaInfo.premultipliedLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue

        guard let atlasCtx = CGContext(
            data: &atlasBuf,
            width: atlasW,
            height: atlasH,
            bitsPerComponent: 8,
            bytesPerRow: atlasBytesPerRow,
            space: colorSpace,
            bitmapInfo: bitmapInfo
        ) else {
            return [:]
        }

        atlasCtx.setFillColor(UIColor.white.cgColor)
        atlasCtx.fill(CGRect(x: 0, y: 0, width: atlasW, height: atlasH))
        atlasCtx.draw(cg, in: CGRect(x: 0, y: 0, width: atlasW, height: atlasH))

        let scaleX = CGFloat(atlasW) / logicalAtlasSize.width
        let scaleY = CGFloat(atlasH) / logicalAtlasSize.height
        let imageScale = atlas.scale
        var results: [Int: RenderedMathFormula] = [:]
        results.reserveCapacity(items.count)

        atlasBuf.withUnsafeBufferPointer { srcPtr in
            guard let srcBase = srcPtr.baseAddress else { return }
            for item in items {
                let pxLeft = max(0, min(atlasW - 1, Int(floor(item.left * scaleX))))
                let pxTop = max(0, min(atlasH - 1, Int(floor(item.top * scaleY))))
                let pxRight = max(pxLeft + 1, min(atlasW, Int(ceil((item.left + item.width) * scaleX))))
                let pxBottom = max(pxTop + 1, min(atlasH, Int(ceil((item.top + item.height) * scaleY))))
                let subW = pxRight - pxLeft
                let subH = pxBottom - pxTop
                guard subW > 0, subH > 0 else { continue }

                let subBytesPerRow = subW * 4
                var subBuf = [UInt8](repeating: 0, count: subH * subBytesPerRow)
                var visiblePixels = 0

                subBuf.withUnsafeMutableBufferPointer { dstPtr in
                    guard let dstBase = dstPtr.baseAddress else { return }
                    for row in 0..<subH {
                        let srcRowOffset = (pxTop + row) * atlasBytesPerRow + pxLeft * 4
                        let dstRowOffset = row * subBytesPerRow
                        var colByte = 0
                        while colByte < subBytesPerRow {
                            let sIdx = srcRowOffset + colByte
                            let r = Int(srcBase[sIdx])
                            let g = Int(srcBase[sIdx + 1])
                            let b = Int(srcBase[sIdx + 2])
                            let luma = (r * 77 + g * 150 + b * 29) >> 8
                            let alpha = 255 - luma
                            if alpha > 2 {
                                dstBase[dstRowOffset + colByte + 3] = UInt8(min(255, alpha))
                                visiblePixels += 1
                            }
                            colByte += 4
                        }
                    }
                }

                guard visiblePixels > 0,
                      let subCtx = CGContext(
                        data: &subBuf,
                        width: subW,
                        height: subH,
                        bitsPerComponent: 8,
                        bytesPerRow: subBytesPerRow,
                        space: colorSpace,
                        bitmapInfo: bitmapInfo
                      ),
                      let outCG = subCtx.makeImage() else {
                    continue
                }

                let img = UIImage(cgImage: outCG, scale: imageScale, orientation: .up)
                    .withRenderingMode(.alwaysTemplate)
                results[item.index] = RenderedMathFormula(
                    image: img,
                    width: item.width,
                    height: item.height,
                    baselineFromBottom: item.baselineFromBottom,
                    isMonochrome: true
                )
            }
        }

        return results
    }

    /// Converts a black-glyph-on-white-background WKWebView snapshot into a crisp transparent
    /// `.alwaysTemplate` UIImage preserving full anti-aliased glyph coverage.
    nonisolated private static func extractTemplateAlphaMask(fromWhiteBgImage image: UIImage) -> UIImage? {
        guard let cg = image.cgImage else { return nil }
        let width = cg.width
        let height = cg.height
        guard width > 0, height > 0 else { return nil }

        let bytesPerRow = width * 4
        let totalBytes = height * bytesPerRow
        var buf = [UInt8](repeating: 255, count: totalBytes)
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        let bitmapInfo = CGImageAlphaInfo.premultipliedLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue

        guard let ctx = CGContext(
            data: &buf,
            width: width,
            height: height,
            bitsPerComponent: 8,
            bytesPerRow: bytesPerRow,
            space: colorSpace,
            bitmapInfo: bitmapInfo
        ) else {
            return nil
        }

        ctx.setFillColor(UIColor.white.cgColor)
        ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
        ctx.draw(cg, in: CGRect(x: 0, y: 0, width: width, height: height))

        var visiblePixels = 0
        buf.withUnsafeMutableBufferPointer { ptr in
            guard let base = ptr.baseAddress else { return }
            var idx = 0
            while idx < totalBytes {
                let r = Int(base[idx])
                let g = Int(base[idx + 1])
                let b = Int(base[idx + 2])
                let luma = (r * 77 + g * 150 + b * 29) >> 8
                let alpha = 255 - luma
                base[idx] = 0
                base[idx + 1] = 0
                base[idx + 2] = 0
                if alpha <= 2 {
                    base[idx + 3] = 0
                } else {
                    base[idx + 3] = UInt8(min(255, alpha))
                    visiblePixels += 1
                }
                idx += 4
            }
        }

        guard visiblePixels > 0, let outCG = ctx.makeImage() else {
            return nil
        }
        return UIImage(cgImage: outCG, scale: image.scale, orientation: .up).withRenderingMode(.alwaysTemplate)
    }

    /// Exact difference-matting alpha recovery from white-matte and black-matte snapshots:
    /// C_black = C_fg * alpha (already premultiplied RGB), alpha = 1 - (C_white - C_black).
    nonisolated private static func extractColoredTransparentImage(whiteBg: UIImage, blackBg: UIImage) -> UIImage? {
        guard let wCG = whiteBg.cgImage, let bCG = blackBg.cgImage else { return nil }
        let width = wCG.width
        let height = wCG.height
        guard width > 0, height > 0, bCG.width == width, bCG.height == height else { return nil }

        let bytesPerRow = width * 4
        let count = height * bytesPerRow
        var wBuf = [UInt8](repeating: 255, count: count)
        var bBuf = [UInt8](repeating: 0, count: count)
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        let bitmapInfo = CGImageAlphaInfo.premultipliedLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue

        guard let wCtx = CGContext(data: &wBuf, width: width, height: height, bitsPerComponent: 8, bytesPerRow: bytesPerRow, space: colorSpace, bitmapInfo: bitmapInfo),
              let bCtx = CGContext(data: &bBuf, width: width, height: height, bitsPerComponent: 8, bytesPerRow: bytesPerRow, space: colorSpace, bitmapInfo: bitmapInfo) else {
            return nil
        }
        let rect = CGRect(x: 0, y: 0, width: width, height: height)
        wCtx.setFillColor(UIColor.white.cgColor)
        wCtx.fill(rect)
        wCtx.draw(wCG, in: rect)

        bCtx.setFillColor(UIColor.black.cgColor)
        bCtx.fill(rect)
        bCtx.draw(bCG, in: rect)

        var visiblePixels = 0
        wBuf.withUnsafeBufferPointer { wPtr in
            bBuf.withUnsafeMutableBufferPointer { bPtr in
                guard let wb = wPtr.baseAddress, let bb = bPtr.baseAddress else { return }
                var idx = 0
                while idx < count {
                    let diffR = max(0, Int(wb[idx]) - Int(bb[idx]))
                    let diffG = max(0, Int(wb[idx + 1]) - Int(bb[idx + 1]))
                    let diffB = max(0, Int(wb[idx + 2]) - Int(bb[idx + 2]))
                    let invAlpha = (diffR + diffG + diffB) / 3
                    let alpha = max(0, min(255, 255 - invAlpha))
                    if alpha <= 2 {
                        bb[idx] = 0
                        bb[idx + 1] = 0
                        bb[idx + 2] = 0
                        bb[idx + 3] = 0
                    } else {
                        bb[idx] = UInt8(min(Int(bb[idx]), alpha))
                        bb[idx + 1] = UInt8(min(Int(bb[idx + 1]), alpha))
                        bb[idx + 2] = UInt8(min(Int(bb[idx + 2]), alpha))
                        bb[idx + 3] = UInt8(alpha)
                        visiblePixels += 1
                    }
                    idx += 4
                }
            }
        }

        guard visiblePixels > 0, let outCG = bCtx.makeImage() else {
            return nil
        }
        return UIImage(cgImage: outCG, scale: whiteBg.scale, orientation: .up).withRenderingMode(.alwaysOriginal)
    }

    // MARK: - WKNavigationDelegate

    public func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        isPageLoaded = true
        let waiters = pageReadyWaiters
        pageReadyWaiters.removeAll()
        for waiter in waiters {
            waiter.resume(returning: true)
        }
    }

    public func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        let waiters = pageReadyWaiters
        pageReadyWaiters.removeAll()
        for waiter in waiters {
            waiter.resume(returning: false)
        }
    }

    public func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        let waiters = pageReadyWaiters
        pageReadyWaiters.removeAll()
        for waiter in waiters {
            waiter.resume(returning: false)
        }
    }

    public func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        self.webView?.removeFromSuperview()
        self.hostContainer?.removeFromSuperview()
        self.webView = nil
        self.hostContainer = nil
        self.isPageLoaded = false
        let waiters = pageReadyWaiters
        pageReadyWaiters.removeAll()
        for waiter in waiters {
            waiter.resume(returning: false)
        }
    }

    // MARK: - Bundle Assets & Renderer HTML

    private static func katexBundleDirectoryURL() -> URL? {
        if let url = Bundle.main.url(forResource: "katex.min", withExtension: "js") {
            return url.deletingLastPathComponent()
        }
        if let url = Bundle.main.url(forResource: "katex.min", withExtension: "js", subdirectory: "katex") {
            return url.deletingLastPathComponent()
        }
        if let url = Bundle.main.url(forResource: "katex.min", withExtension: "js", subdirectory: "Resources/katex") {
            return url.deletingLastPathComponent()
        }
        return nil
    }

    private static let rendererHTML: String = """
    <!DOCTYPE html>
    <html>
    <head>
      <meta charset="utf-8" />
      <meta name="viewport" content="width=device-width, initial-scale=1.0, maximum-scale=1.0" />
      <link rel="stylesheet" href="katex.min.css" />
      <style>
        * { box-sizing: border-box; }
        html, body {
          margin: 0;
          padding: 0;
          background: #FFFFFF;
          overflow: hidden;
          -webkit-font-smoothing: antialiased;
          font-family: -apple-system, BlinkMacSystemFont, "PingFang SC", "Hiragino Sans GB", sans-serif;
        }
        #stage {
          position: fixed;
          top: 0;
          left: 0;
          display: inline-flex;
          align-items: baseline;
          padding: 1px 2px;
          background: transparent;
          color: #000000;
          white-space: nowrap;
        }
        #stage.display-mode {
          padding: 3px 5px;
        }
        #stage .katex-display, #batch-stage .katex-display {
          margin: 0 !important;
          padding: 0 !important;
          display: inline-block !important;
        }
        #stage .katex-display > .katex, #batch-stage .katex-display > .katex {
          display: inline-block !important;
          text-align: left !important;
        }
        #baseline-probe, .batch-probe {
          display: inline-block;
          width: 0;
          height: 0;
          overflow: hidden;
        }
        #batch-stage {
          position: fixed;
          top: 0;
          left: 0;
          display: none;
          flex-direction: column;
          align-items: flex-start;
          gap: 6px;
          padding: 4px;
          background: transparent;
          color: #000000;
        }
        .batch-item {
          display: inline-flex;
          align-items: baseline;
          padding: 1px 2px;
          background: transparent;
          color: #000000;
          white-space: nowrap;
        }
        .batch-item.display-mode {
          padding: 3px 5px;
        }
      </style>
      <script src="katex.min.js"></script>
      <script src="mhchem.min.js"></script>
    </head>
    <body>
      <div id="stage"><span id="formula"></span><span id="baseline-probe"></span></div>
      <div id="batch-stage"></div>
      <script>
        let __fontsWarmed = false;
        window.setStageBg = async function(bgHex) {
          document.documentElement.style.background = bgHex || '#FFFFFF';
          document.body.style.background = bgHex || '#FFFFFF';
          await new Promise(function(resolve) { requestAnimationFrame(resolve); });
          return true;
        };
        window.renderBatch = async function(items) {
          if (typeof katex === 'undefined' || !Array.isArray(items) || items.length === 0) {
            return { ok: false, error: 'katex_missing_or_empty' };
          }
          document.documentElement.style.background = '#FFFFFF';
          document.body.style.background = '#FFFFFF';
          const singleStage = document.getElementById('stage');
          const singleFormula = document.getElementById('formula');
          const batchStage = document.getElementById('batch-stage');
          singleFormula.innerHTML = '';
          singleStage.style.display = 'none';
          batchStage.innerHTML = '';
          batchStage.style.display = 'flex';

          const nodes = [];
          for (let i = 0; i < items.length; i++) {
            const item = items[i];
            const wrap = document.createElement('div');
            wrap.className = item.displayMode ? 'batch-item display-mode' : 'batch-item';
            wrap.style.fontSize = item.fontSizePx + 'px';
            const fSpan = document.createElement('span');
            const pSpan = document.createElement('span');
            pSpan.className = 'batch-probe';
            wrap.appendChild(fSpan);
            wrap.appendChild(pSpan);
            let ok = false;
            try {
              katex.render(item.latex, fSpan, {
                displayMode: !!item.displayMode,
                throwOnError: true,
                strict: 'ignore',
                trust: false,
                output: 'html',
                maxSize: 50,
                maxExpand: 300
              });
              ok = true;
            } catch (_) {
              ok = false;
            }
            if (ok) {
              batchStage.appendChild(wrap);
              nodes.push({ index: i, ok: true, wrap: wrap, fSpan: fSpan, pSpan: pSpan });
            } else {
              nodes.push({ index: i, ok: false });
            }
          }

          if (!__fontsWarmed && document.fonts && document.fonts.ready) {
            try { await document.fonts.ready; } catch (_) {}
            __fontsWarmed = true;
          }
          await new Promise(function(resolve) {
            requestAnimationFrame(resolve);
          });

          const results = [];
          let maxRight = 0;
          let maxBottom = 0;
          for (let i = 0; i < nodes.length; i++) {
            const n = nodes[i];
            if (!n.ok) {
              results.push({ index: n.index, ok: false });
              continue;
            }
            const wr = n.wrap.getBoundingClientRect();
            const fr = n.fSpan.getBoundingClientRect();
            const pr = n.pSpan.getBoundingClientRect();
            const left = Math.max(0, Math.floor(Math.min(wr.left, fr.left)));
            const top = Math.max(0, Math.floor(Math.min(wr.top, fr.top)));
            const right = Math.ceil(Math.max(wr.right, fr.right) + 1);
            const bottom = Math.ceil(Math.max(wr.bottom, fr.bottom) + 1);
            const w = Math.max(1, right - left);
            const h = Math.max(1, bottom - top);
            const baselineFromBottom = Math.max(0, bottom - pr.bottom);
            if (right > maxRight) maxRight = right;
            if (bottom > maxBottom) maxBottom = bottom;
            results.push({
              index: n.index,
              ok: true,
              left: left,
              top: top,
              width: w,
              height: h,
              baselineFromBottom: baselineFromBottom
            });
          }

          return {
            ok: true,
            stageWidth: Math.max(1, maxRight + 2),
            stageHeight: Math.max(1, maxBottom + 2),
            results: results
          };
        };
        window.renderFormula = async function(latex, displayMode, fontSizePx, textColorHex, bgHex) {
          if (typeof katex === 'undefined') {
            return { ok: false, error: 'katex_missing' };
          }
          document.documentElement.style.background = bgHex || '#FFFFFF';
          document.body.style.background = bgHex || '#FFFFFF';
          const batchStage = document.getElementById('batch-stage');
          batchStage.innerHTML = '';
          batchStage.style.display = 'none';
          const stage = document.getElementById('stage');
          stage.style.display = 'inline-flex';
          const formulaEl = document.getElementById('formula');
          const probe = document.getElementById('baseline-probe');
          stage.className = displayMode ? 'display-mode' : '';
          stage.style.fontSize = fontSizePx + 'px';
          stage.style.color = textColorHex || '#000000';
          formulaEl.innerHTML = '';
          try {
            katex.render(latex, formulaEl, {
              displayMode: !!displayMode,
              throwOnError: true,
              strict: 'ignore',
              trust: false,
              output: 'html',
              maxSize: 50,
              maxExpand: 300
            });
          } catch (e) {
            return { ok: false, error: String(e && e.message || e) };
          }
          if (!__fontsWarmed && document.fonts && document.fonts.ready) {
            try { await document.fonts.ready; } catch (_) {}
            __fontsWarmed = true;
          }
          await new Promise(function(resolve) {
            requestAnimationFrame(resolve);
          });
          const stageRect = stage.getBoundingClientRect();
          const formulaRect = formulaEl.getBoundingClientRect();
          const probeRect = probe.getBoundingClientRect();
          const left = Math.max(0, Math.floor(Math.min(stageRect.left, formulaRect.left)));
          const top = Math.max(0, Math.floor(Math.min(stageRect.top, formulaRect.top)));
          const right = Math.ceil(Math.max(stageRect.right, formulaRect.right) + 1);
          const bottom = Math.ceil(Math.max(stageRect.bottom, formulaRect.bottom) + 1);
          const w = Math.max(1, right - left);
          const h = Math.max(1, bottom - top);
          const baselineFromBottom = Math.max(0, bottom - probeRect.bottom);
          return {
            ok: true,
            left: left,
            top: top,
            width: w,
            height: h,
            baselineFromBottom: baselineFromBottom
          };
        };
      </script>
    </body>
    </html>
    """
}
