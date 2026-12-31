import AVFoundation

/// Records on the phone with an encoder of its own, so neither the network nor
/// changes to the live stream affect it. The file is written in one-second
/// pieces: if the app is killed, all but the last second still plays.
final class Recorder {
    let url: URL
    private let writer: AVAssetWriter
    private let video: AVAssetWriterInput
    private let pictures: AVAssetWriterInputPixelBufferAdaptor
    private let sound: AVAssetWriterInput
    private let queue = DispatchQueue(label: "recorder", qos: .userInitiated)
    private let onBroken: (String) -> Void
    private var start: Int64?
    private var checked: Int64 = 0
    private var broken = false

    /// Room to keep free on the phone.
    static let spare = 300 << 20

    /// About half a bit per pixel: visually lossless for normal scenes.
    static func bitrate(_ w: Int, _ h: Int, _ fps: Int) -> Int { clamp(w * h * fps / 2, 10_000_000...100_000_000) }

    static func free(_ url: URL) -> Int {
        (try? url.deletingLastPathComponent().resourceValues(forKeys: [.volumeAvailableCapacityKey]))?.volumeAvailableCapacity ?? .max
    }

    init(_ url: URL, width: Int, height: Int, fps: Int, bitrate: Int, onBroken: @escaping (String) -> Void) throws {
        self.url = url
        self.onBroken = onBroken
        writer = try AVAssetWriter(outputURL: url, fileType: .mp4)
        writer.movieFragmentInterval = CMTime(value: 1, timescale: 1)
        // H.264 plays and uploads everywhere; H.265 does not.
        video = AVAssetWriterInput(mediaType: .video, outputSettings: [
            AVVideoCodecKey: AVVideoCodecType.h264, AVVideoWidthKey: width, AVVideoHeightKey: height,
            AVVideoScalingModeKey: AVVideoScalingModeResizeAspect, // black bars if the phone is turned meanwhile
            AVVideoColorPropertiesKey: [
                AVVideoColorPrimariesKey: AVVideoColorPrimaries_ITU_R_709_2, AVVideoTransferFunctionKey: AVVideoTransferFunction_ITU_R_709_2,
                AVVideoYCbCrMatrixKey: AVVideoYCbCrMatrix_ITU_R_709_2,
            ],
            AVVideoCompressionPropertiesKey: [
                AVVideoAverageBitRateKey: bitrate, AVVideoExpectedSourceFrameRateKey: fps, AVVideoMaxKeyFrameIntervalDurationKey: 1,
                AVVideoProfileLevelKey: AVVideoProfileLevelH264HighAutoLevel, AVVideoAllowFrameReorderingKey: false,
            ] as [String: Any],
        ])
        sound = AVAssetWriterInput(mediaType: .audio, outputSettings: [
            AVFormatIDKey: kAudioFormatMPEG4AAC, AVSampleRateKey: AudioEncoder.rate, AVNumberOfChannelsKey: 1, AVEncoderBitRateKey: 160_000,
        ])
        pictures = AVAssetWriterInputPixelBufferAdaptor(assetWriterInput: video, sourcePixelBufferAttributes: nil)
        for i in [video, sound] {
            i.expectsMediaDataInRealTime = true
            if !writer.canAdd(i) { throw LinkError("unsupported format") }
            writer.add(i)
        }
        if !writer.startWriting() { throw writer.error ?? LinkError("cannot write") }
    }

    var bytes: Int { (try? FileManager.default.attributesOfItem(atPath: url.path)[.size] as? Int) ?? 0 }

    func video(_ picture: CVPixelBuffer, _ pts: Int64) {
        queue.async { [self] in
            if broken { return }
            if start == nil {
                start = pts
                writer.startSession(atSourceTime: time(pts))
            }
            if pts - checked > 1_000_000 {
                checked = pts
                if Self.free(url) < Self.spare { return fail("the phone is nearly full") }
            }
            // Not ready means the disk or encoder is behind: skip this one rather than hold up the camera.
            if video.isReadyForMoreMediaData && !pictures.append(picture, withPresentationTime: time(pts)) { failed() }
        }
    }

    func audio(_ block: AVAudioPCMBuffer, _ pts: Int64) {
        queue.async { [self] in
            guard !broken, let start, pts >= start, sound.isReadyForMoreMediaData else { return }
            var s: CMSampleBuffer?
            var timing = CMSampleTimingInfo(duration: CMTime(value: 1, timescale: CMTimeScale(AudioEncoder.rate)), presentationTimeStamp: time(pts), decodeTimeStamp: .invalid)
            CMSampleBufferCreate(
                allocator: nil, dataBuffer: nil, dataReady: false, makeDataReadyCallback: nil, refcon: nil, formatDescription: block.format.formatDescription,
                sampleCount: CMItemCount(block.frameLength), sampleTimingEntryCount: 1, sampleTimingArray: &timing, sampleSizeEntryCount: 0, sampleSizeArray: nil, sampleBufferOut: &s)
            guard let s, CMSampleBufferSetDataBufferFromAudioBufferList(s, blockBufferAllocator: nil, blockBufferMemoryAllocator: nil, flags: 0, bufferList: block.audioBufferList) == noErr else { return }
            if !sound.append(s) { failed() }
        }
    }

    private func time(_ us: Int64) -> CMTime { CMTime(value: us, timescale: 1_000_000) }
    private func failed() { fail(writer.error?.localizedDescription ?? "cannot write") }
    private func fail(_ why: String) { if !broken { broken = true; onBroken(why) } }

    /// Finishes the file. False if there is nothing worth keeping.
    func stop(_ done: @escaping (Bool) -> Void) {
        queue.async { [self] in
            if start == nil { writer.cancelWriting(); return done(false) }
            if writer.status != .writing { return done(bytes > 0) } // what is there still plays
            video.markAsFinished()
            sound.markAsFinished()
            writer.finishWriting { done(self.bytes > 0) }
        }
    }
}
