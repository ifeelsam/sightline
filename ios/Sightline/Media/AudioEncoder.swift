import AVFoundation

/// Microphone to AAC-LC, 48 kHz mono. While the microphone is off, or taken by
/// a phone call, silence is sent instead, so the stream (and any recording of
/// it) keeps its audio track. It has a capture session of its own, so switching
/// the microphone never disturbs the picture.
final class AudioEncoder: NSObject, AVCaptureAudioDataOutputSampleBufferDelegate {
    static let rate = 48_000
    static let block = 1024
    /// AudioSpecificConfig: AAC-LC, 48 kHz, mono.
    static let config = Data([0x11, 0x88])

    private static let blockTime = Int64(block) * 1_000_000 / Int64(rate)
    private static let maxDrift: Int64 = 60_000

    private let queue = DispatchQueue(label: "audio", qos: .userInteractive)
    private let format = AVAudioFormat(standardFormatWithSampleRate: Double(rate), channels: 1)!
    private let aac: AVAudioConverter
    private let onBlock: (AVAudioPCMBuffer, Int64) -> Void
    private let onFrame: (Int64, Data) -> Void
    private var session: AVCaptureSession?
    private var resampler: AVAudioConverter?
    private var samples: [Float] = []
    /// When the next block starts, and when the microphone was last heard.
    private var next: Int64
    private var heard: Int64 = 0
    private var timer: DispatchSourceTimer?
    private var mic = false
    private var tried = 0.0

    /// `onBlock` gets the sound itself, for recordings. Both run on the audio queue.
    init?(bitrate: Int, onBlock: @escaping (AVAudioPCMBuffer, Int64) -> Void, onFrame: @escaping (Int64, Data) -> Void) {
        var d = AudioStreamBasicDescription(
            mSampleRate: Double(Self.rate), mFormatID: kAudioFormatMPEG4AAC, mFormatFlags: 0, mBytesPerPacket: 0,
            mFramesPerPacket: UInt32(Self.block), mBytesPerFrame: 0, mChannelsPerFrame: 1, mBitsPerChannel: 0, mReserved: 0)
        guard let out = AVAudioFormat(streamDescription: &d), let c = AVAudioConverter(from: format, to: out) else { return nil }
        c.bitRate = bitrate
        aac = c
        self.onBlock = onBlock
        self.onFrame = onFrame
        next = Int64(now() * 1e6)
        super.init()
        let t = DispatchSource.makeTimerSource(queue: queue)
        t.schedule(deadline: .now(), repeating: .milliseconds(20))
        t.setEventHandler { [weak self] in self?.fillGaps() }
        t.resume()
        timer = t
    }

    func setMic(_ on: Bool) {
        queue.async { [self] in
            if on == mic { return }
            mic = on
            restart()
        }
    }

    private func restart() {
        close()
        tried = now()
        session = mic ? open() : nil
        session?.startRunning()
    }

    private func close() {
        (session?.outputs.first as? AVCaptureAudioDataOutput)?.setSampleBufferDelegate(nil, queue: nil)
        session?.stopRunning()
        session = nil
    }

    func stop() {
        queue.sync {
            timer?.cancel()
            close()
        }
    }

    private func open() -> AVCaptureSession? {
        guard AVCaptureDevice.authorizationStatus(for: .audio) == .authorized, let d = AVCaptureDevice.default(for: .audio),
              let input = try? AVCaptureDeviceInput(device: d) else { return nil }
        let s = AVCaptureSession()
        let out = AVCaptureAudioDataOutput()
        guard s.canAddInput(input), s.canAddOutput(out) else { return nil }
        s.addInput(input)
        s.addOutput(out)
        out.setSampleBufferDelegate(self, queue: queue)
        resampler = nil
        return s
    }

    func captureOutput(_ output: AVCaptureOutput, didOutput sample: CMSampleBuffer, from connection: AVCaptureConnection) {
        guard let s = session, output === s.outputs.first, let d = sample.formatDescription, let pcm = pcm(sample, d) else { return }
        if resampler?.inputFormat != pcm.format { resampler = AVAudioConverter(from: pcm.format, to: format) }
        guard let r = resampler,
              let out = AVAudioPCMBuffer(pcmFormat: format, frameCapacity: AVAudioFrameCount(Double(pcm.frameLength) * 48_000 / pcm.format.sampleRate) + 64) else { return }
        var given = false
        r.convert(to: out, error: nil) { _, status in
            status.pointee = given ? .noDataNow : .haveData
            defer { given = true }
            return given ? nil : pcm
        }
        heard = Int64(now() * 1e6)
        // Count samples for even timestamps; follow the clock if they drift apart.
        let at = hostMicroseconds(sample.presentationTimeStamp, s) - Int64(samples.count) * 1_000_000 / Int64(Self.rate)
        if abs(at - next) > Self.maxDrift { next = max(at, next) }
        samples.append(contentsOf: UnsafeBufferPointer(start: out.floatChannelData![0], count: Int(out.frameLength)))
        encode()
    }

    private func pcm(_ s: CMSampleBuffer, _ d: CMFormatDescription) -> AVAudioPCMBuffer? {
        let f = AVAudioFormat(cmAudioFormatDescription: d)
        let n = AVAudioFrameCount(s.numSamples)
        guard n > 0, let b = AVAudioPCMBuffer(pcmFormat: f, frameCapacity: n) else { return nil }
        b.frameLength = n
        return CMSampleBufferCopyPCMDataIntoAudioBufferList(s, at: 0, frameCount: Int32(n), into: b.mutableAudioBufferList) == noErr ? b : nil
    }

    private var phase = 0.0

    /// Runs 50 times a second. The microphone delivers more often than every 200 ms.
    private func fillGaps() {
        let t = Int64(now() * 1e6)
        if t - heard < 200_000 { return }
        // iOS itself resumes after a phone call; anything else that stopped the microphone needs a new start.
        if mic && now() - tried > 1 && session?.isRunning != true && session?.isInterrupted != true { restart() }
        if t - next > 1_000_000 { next = t - Self.blockTime } // after sleeping
        while next + Self.blockTime <= t {
            #if targetEnvironment(simulator) // there is no microphone: a tone when it is on
            for _ in 0..<Self.block { samples.append(mic ? Float(sin(phase)) * 0.2 : 0); phase += 2 * .pi * 440 / Double(Self.rate) }
            #else
            samples.append(contentsOf: repeatElement(0, count: Self.block))
            #endif
            encode()
        }
    }

    private func encode() {
        while samples.count >= Self.block {
            let pcm = AVAudioPCMBuffer(pcmFormat: format, frameCapacity: AVAudioFrameCount(Self.block))!
            pcm.frameLength = pcm.frameCapacity
            samples.withUnsafeBufferPointer { pcm.floatChannelData![0].update(from: $0.baseAddress!, count: Self.block) }
            samples.removeFirst(Self.block)
            let pts = next
            next += Self.blockTime
            onBlock(pcm, pts)
            let out = AVAudioCompressedBuffer(format: aac.outputFormat, packetCapacity: 1, maximumPacketSize: aac.maximumOutputPacketSize)
            var given = false
            let status = aac.convert(to: out, error: nil) { _, status in
                status.pointee = given ? .noDataNow : .haveData
                defer { given = true }
                return given ? nil : pcm
            }
            if status == .error || out.byteLength == 0 { continue }
            // The encoder holds sound back; its packets are that much older than what went in.
            let late = Int64(aac.primeInfo.leadingFrames) * 1_000_000 / Int64(Self.rate)
            onFrame(pts - late, Data(bytes: out.data, count: Int(out.byteLength)))
        }
    }
}

/// A capture time in microseconds on the clock of `now()`, which picture and sound share.
func hostMicroseconds(_ t: CMTime, _ s: AVCaptureSession) -> Int64 {
    let host = CMClockGetHostTimeClock()
    let c = s.synchronizationClock ?? host
    return Int64(CMSyncConvertTime(t, from: c, to: host).seconds * 1e6)
}
