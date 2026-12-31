import AVFoundation

/// Plays the stream's AAC as it arrives, about a tenth of a second behind.
final class Sound {
    /// Waiting sound beyond this is skipped, so that it cannot fall behind the picture.
    private static let most = 0.3
    /// Played as silence first, against small gaps in the network.
    private static let cushion = 0.08

    private let queue = DispatchQueue(label: "sound")
    private var engine: AVAudioEngine?
    private var node = AVAudioPlayerNode()
    private var decoder: AACDecoder?
    private var waiting = 0.0
    private var generation = 0
    private var muted = true
    private var observer: NSObjectProtocol?

    func setMuted(_ m: Bool) { queue.async { self.muted = m; if m { self.close() } } }

    func play(_ packet: Data, _ format: AVAudioFormat) {
        queue.async { [self] in
            if muted { return }
            if decoder?.input != format { close(); decoder = AACDecoder(format) }
            guard let pcm = decoder?.decode(packet) else { return }
            if engine == nil && !open(pcm.format) { return }
            if waiting > Self.most { return }
            if waiting <= 0, let quiet = AVAudioPCMBuffer(pcmFormat: pcm.format, frameCapacity: AVAudioFrameCount(Self.cushion * pcm.format.sampleRate)) {
                quiet.frameLength = quiet.frameCapacity // new buffers are zeroed
                schedule(quiet)
            }
            schedule(pcm)
        }
    }

    private func schedule(_ b: AVAudioPCMBuffer) {
        let seconds = Double(b.frameLength) / b.format.sampleRate, g = generation
        waiting += seconds
        node.scheduleBuffer(b, completionCallbackType: .dataPlayedBack) { [weak self] _ in
            self?.queue.async { if let self, self.generation == g { self.waiting -= seconds } }
        }
    }

    private func open(_ f: AVAudioFormat) -> Bool {
        let e = AVAudioEngine()
        node = AVAudioPlayerNode()
        e.attach(node)
        e.connect(node, to: e.mainMixerNode, format: f)
        do { try e.start() } catch { return false } // no speaker; tried again with the next packet
        node.play()
        engine = e
        // Other headphones: start over with them.
        observer = NotificationCenter.default.addObserver(forName: .AVAudioEngineConfigurationChange, object: e, queue: nil) { [weak self] _ in
            self?.queue.async { self?.close() }
        }
        return true
    }

    private func close() {
        observer.map(NotificationCenter.default.removeObserver)
        observer = nil
        engine?.stop()
        engine = nil
        decoder = nil
        waiting = 0
        generation += 1
    }
}

final class AACDecoder {
    let input: AVAudioFormat
    private let output: AVAudioFormat
    private let converter: AVAudioConverter

    init?(_ f: AVAudioFormat) {
        guard let o = AVAudioFormat(standardFormatWithSampleRate: f.sampleRate, channels: f.channelCount), let c = AVAudioConverter(from: f, to: o) else { return nil }
        (input, output, converter) = (f, o, c)
    }

    func decode(_ packet: Data) -> AVAudioPCMBuffer? {
        let from = AVAudioCompressedBuffer(format: input, packetCapacity: 1, maximumPacketSize: packet.count)
        packet.withUnsafeBytes { from.data.copyMemory(from: $0.baseAddress!, byteCount: packet.count) }
        from.byteLength = UInt32(packet.count)
        from.packetCount = 1
        from.packetDescriptions?.pointee = AudioStreamPacketDescription(mStartOffset: 0, mVariableFramesInPacket: 0, mDataByteSize: UInt32(packet.count))
        guard let to = AVAudioPCMBuffer(pcmFormat: output, frameCapacity: 2048) else { return nil }
        var given = false, error: NSError?
        converter.convert(to: to, error: &error) { _, status in
            status.pointee = given ? .noDataNow : .haveData
            defer { given = true }
            return given ? nil : from
        }
        return error == nil && to.frameLength > 0 ? to : nil
    }
}
