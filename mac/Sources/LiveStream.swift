import AVFoundation

/// One camera's live stream from the hub (/ws/stream), as frames the system can play.
/// Reconnects until it is stopped. Everything here runs on one task.
final class LiveStream {
    struct Stats { var fps = 0; var mbit = 0.0; var viewers = 0 }
    enum Event {
        case connected, lost
        case online(Bool, path: String?)
        case size(width: Int, height: Int)
        case state(CameraState)
        case caps
        case stats(Stats, HubRecording?)
    }

    private let url: URL
    private let onEvent: (Event) -> Void
    private let onVideo: (CMSampleBuffer) -> Void
    private let onAudio: (Data, AVAudioFormat) -> Void
    private var task: Task<Void, Never>?

    private var h265 = false
    private var format: CMVideoFormatDescription?
    private var audio: AVAudioFormat?

    init(_ url: URL, onEvent: @escaping (Event) -> Void, onVideo: @escaping (CMSampleBuffer) -> Void, onAudio: @escaping (Data, AVAudioFormat) -> Void) {
        self.url = url
        self.onEvent = onEvent
        self.onVideo = onVideo
        self.onAudio = onAudio
        task = Task.detached(priority: .userInitiated) { [weak self] in
            var wait = 0.5
            while !Task.isCancelled {
                if await self?.play() == true { wait = 0.5 }
                if Task.isCancelled { return }
                self?.onEvent(.lost)
                try? await Task.sleep(nanoseconds: UInt64(wait * 1e9))
                wait = min(wait * 2, 5)
            }
        }
    }

    func stop() { task?.cancel() }
    deinit { task?.cancel() }

    /// Plays until the connection ends; true if there was one.
    private func play() async -> Bool {
        let ws = HubAPI.session.webSocketTask(with: url)
        ws.maximumMessageSize = 32 << 20 // keyframes in 4K are big
        ws.resume()
        // The hub says something every 2 s. Silence means that it is gone, e.g. after the Mac slept.
        let heard = Heard()
        let watch = Task {
            while !Task.isCancelled {
                try? await Task.sleep(nanoseconds: 1_000_000_000)
                if heard.silence > 6 { ws.cancel(with: .goingAway, reason: nil) }
            }
        }
        defer { watch.cancel(); ws.cancel(with: .goingAway, reason: nil) }
        format = nil
        audio = nil
        var connected = false
        return await withTaskCancellationHandler {
            while let m = try? await ws.receive() {
                heard.now()
                if !connected { connected = true; onEvent(.connected) }
                switch m {
                case .string(let s): text(Data(s.utf8))
                case .data(let d): media(d)
                @unknown default: break
                }
            }
            return connected
        } onCancel: { ws.cancel(with: .goingAway, reason: nil) }
    }

    private final class Heard: @unchecked Sendable {
        private let lock = NSLock()
        private var last = ProcessInfo.processInfo.systemUptime
        func now() { lock.withLock { last = ProcessInfo.processInfo.systemUptime } }
        var silence: Double { lock.withLock { ProcessInfo.processInfo.systemUptime - last } }
    }

    private struct Message: Decodable {
        struct Video: Decodable { var codec: String; var width: Int; var height: Int }
        struct Audio: Decodable { var codec: String; var sampleRate: Double; var channels: UInt32 }
        var type: String
        var camera: Camera?
        var video: Video?
        var audio: Audio?
        var state: CameraState?
        var online: Bool?
        var path: String?
        var fps: Double?
        var kbps: Double?
        var viewers: Int?
        var recording: HubRecording?
    }

    private func text(_ d: Data) {
        guard let m = try? HubAPI.decoder.decode(Message.self, from: d) else { return }
        switch m.type {
        case "camera":
            guard let c = m.camera else { return }
            onEvent(.online(c.online, path: c.path))
            if let s = c.state { onEvent(.state(s)) }
        case "init":
            guard let v = m.video else { return }
            h265 = v.codec.hasPrefix("hvc1") || v.codec.hasPrefix("hev1")
            format = nil // wait for a keyframe
            audio = m.audio.flatMap {
                var a = AudioStreamBasicDescription(mSampleRate: $0.sampleRate, mFormatID: kAudioFormatMPEG4AAC, mFormatFlags: 0, mBytesPerPacket: 0,
                                                    mFramesPerPacket: 1024, mBytesPerFrame: 0, mChannelsPerFrame: $0.channels, mBitsPerChannel: 0, mReserved: 0)
                return AVAudioFormat(streamDescription: &a)
            }
            onEvent(.size(width: v.width, height: v.height))
        case "resync": format = nil // frames are missing: wait for a keyframe
        case "online": onEvent(.online(m.online ?? false, path: m.path))
        case "state": if let s = m.state { onEvent(.state(s)) }
        case "caps": onEvent(.caps)
        case "stats":
            onEvent(.online(m.online ?? false, path: m.path))
            onEvent(.stats(Stats(fps: Int((m.fps ?? 0).rounded()), mbit: (m.kbps ?? 0) / 1000, viewers: m.viewers ?? 0), m.recording))
        default: break
        }
    }

    /// [u8 track][u8 flags: 1=key][i64 pts µs][data]
    private func media(_ d: Data) {
        guard d.count > 10 else { return }
        let key = d[d.startIndex + 1] & 1 == 1
        let body = d.dropFirst(10)
        if d[d.startIndex] == 1 {
            if let audio { onAudio(Data(body), audio) }
            return
        }
        let pts = d.dropFirst(2).prefix(8).reduce(Int64(0)) { $0 << 8 | Int64($1) }
        let frame = Frame(annexB: Data(body), h265: h265)
        if key, let f = frame.format(h265: h265) { format = f }
        if let format, let s = frame.sample(format, pts: pts, key: key) { onVideo(s) }
    }
}

/// An H.264 or H.265 frame, taken apart as the system wants it.
struct Frame {
    /// Parameter sets, only in keyframes.
    private(set) var sets: [Data] = []
    /// The picture, each unit with its length in front.
    private(set) var picture = Data()

    init(annexB d: Data, h265: Bool) {
        picture.reserveCapacity(d.count + 16)
        d.withUnsafeBytes { (b: UnsafeRawBufferPointer) in
            func add(_ from: Int, _ to: Int) {
                var e = to
                while e > from && b[e - 1] == 0 { e -= 1 } // zeros before a start code belong to it
                if e == from { return }
                let unit = UnsafeRawBufferPointer(rebasing: b[from..<e])
                let type = h265 ? unit[0] >> 1 & 0x3f : unit[0] & 0x1f
                if h265 ? (32...34).contains(type) : (7...8).contains(type) { return sets.append(Data(unit)) }
                if type == (h265 ? 35 : 9) { return } // delimiters mean nothing here
                withUnsafeBytes(of: UInt32(unit.count).bigEndian) { picture.append(contentsOf: $0) }
                picture.append(contentsOf: unit)
            }
            var start: Int?, i = 0
            while i + 2 < b.count {
                if b[i + 2] > 1 { i += 3; continue } // no start code can include this byte
                if b[i] == 0 && b[i + 1] == 0 && b[i + 2] == 1 {
                    if let start { add(start, i) }
                    i += 3
                    start = i
                } else { i += 1 }
            }
            if let start { add(start, b.count) }
        }
    }

    func format(h265: Bool) -> CMVideoFormatDescription? {
        if sets.count < (h265 ? 3 : 2) { return nil }
        // NSData keeps its bytes in place while the array lives.
        let all = sets.map { $0 as NSData }
        return withExtendedLifetime(all) {
            let pointers = all.map { $0.bytes.assumingMemoryBound(to: UInt8.self) }, sizes = all.map(\.length)
            var out: CMFormatDescription?
            if h265 {
                CMVideoFormatDescriptionCreateFromHEVCParameterSets(allocator: nil, parameterSetCount: all.count, parameterSetPointers: pointers,
                                                                    parameterSetSizes: sizes, nalUnitHeaderLength: 4, extensions: nil, formatDescriptionOut: &out)
            } else {
                CMVideoFormatDescriptionCreateFromH264ParameterSets(allocator: nil, parameterSetCount: all.count, parameterSetPointers: pointers,
                                                                    parameterSetSizes: sizes, nalUnitHeaderLength: 4, formatDescriptionOut: &out)
            }
            return out
        }
    }

    /// To be shown as soon as it is decoded.
    func sample(_ format: CMVideoFormatDescription, pts: Int64, key: Bool) -> CMSampleBuffer? {
        if picture.isEmpty { return nil }
        var block: CMBlockBuffer?
        guard CMBlockBufferCreateWithMemoryBlock(allocator: nil, memoryBlock: nil, blockLength: picture.count, blockAllocator: nil, customBlockSource: nil,
                                                 offsetToData: 0, dataLength: picture.count, flags: kCMBlockBufferAssureMemoryNowFlag, blockBufferOut: &block) == noErr,
              let block, picture.withUnsafeBytes({ CMBlockBufferReplaceDataBytes(with: $0.baseAddress!, blockBuffer: block, offsetIntoDestination: 0, dataLength: picture.count) }) == noErr
        else { return nil }
        var timing = CMSampleTimingInfo(duration: .invalid, presentationTimeStamp: CMTime(value: pts, timescale: 1_000_000), decodeTimeStamp: .invalid)
        var size = picture.count
        var out: CMSampleBuffer?
        CMSampleBufferCreateReady(allocator: nil, dataBuffer: block, formatDescription: format, sampleCount: 1, sampleTimingEntryCount: 1, sampleTimingArray: &timing,
                                  sampleSizeEntryCount: 1, sampleSizeArray: &size, sampleBufferOut: &out)
        if let out, let a = (CMSampleBufferGetSampleAttachmentsArray(out, createIfNecessary: true) as? [NSMutableDictionary])?.first {
            a[kCMSampleAttachmentKey_DisplayImmediately] = true
            a[kCMSampleAttachmentKey_NotSync] = !key
        }
        return out
    }
}
