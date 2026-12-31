import VideoToolbox

/// Hardware H.264 or H.265. Output is Annex-B, as the hub expects. Pictures of
/// another size than `config` are scaled by the system.
final class VideoEncoder {
    struct Config: Equatable {
        let codec: String
        let width, height, fps, keyframeInterval: Int
    }

    let config: Config
    private let session: VTCompressionSession
    private let onConfig: (Data) -> Void
    private let onFrame: (Bool, Int64, Data) -> Void
    private let onError: (String) -> Void
    private var parameters = Data()
    private var wantsKeyframe = false

    /// The callbacks run on a thread of the encoder, one at a time.
    init(_ c: Config, bitrate: Int, onConfig: @escaping (Data) -> Void, onFrame: @escaping (Bool, Int64, Data) -> Void, onError: @escaping (String) -> Void) throws {
        config = c
        self.onConfig = onConfig
        self.onFrame = onFrame
        self.onError = onError
        var s: VTCompressionSession?
        let status = VTCompressionSessionCreate(
            allocator: nil, width: Int32(c.width), height: Int32(c.height), codecType: Self.type(c.codec), encoderSpecification: nil,
            imageBufferAttributes: nil, compressedDataAllocator: nil, outputCallback: nil, refcon: nil, compressionSessionOut: &s)
        guard status == noErr, let s else { throw LinkError("the encoder does not start (\(status))") }
        session = s
        set(kVTCompressionPropertyKey_RealTime, true)
        set(kVTCompressionPropertyKey_AllowFrameReordering, false)
        set(kVTCompressionPropertyKey_ProfileLevel, c.codec == "h265" ? kVTProfileLevel_HEVC_Main_AutoLevel : kVTProfileLevel_H264_High_AutoLevel)
        set(kVTCompressionPropertyKey_ExpectedFrameRate, c.fps)
        set(kVTCompressionPropertyKey_MaxKeyFrameInterval, c.fps * c.keyframeInterval)
        set(kVTCompressionPropertyKey_MaxKeyFrameIntervalDuration, c.keyframeInterval)
        set(kVTCompressionPropertyKey_ColorPrimaries, kCVImageBufferColorPrimaries_ITU_R_709_2)
        set(kVTCompressionPropertyKey_TransferFunction, kCVImageBufferTransferFunction_ITU_R_709_2)
        set(kVTCompressionPropertyKey_YCbCrMatrix, kCVImageBufferYCbCrMatrix_ITU_R_709_2)
        setBitrate(bitrate)
        VTCompressionSessionPrepareToEncodeFrames(session)
    }

    deinit { VTCompressionSessionInvalidate(session) }

    private func set(_ key: CFString, _ value: Any) { VTSessionSetProperty(session, key: key, value: value as CFTypeRef) }

    func setBitrate(_ bps: Int) {
        set(kVTCompressionPropertyKey_AverageBitRate, bps)
        // Bursts are what makes Wi-Fi stutter: at most 1.5 times the average in any second.
        set(kVTCompressionPropertyKey_DataRateLimits, [bps * 3 / 16, 1] as [NSNumber])
    }

    func requestKeyframe() { wantsKeyframe = true }

    /// Call from one queue.
    func encode(_ picture: CVPixelBuffer, _ pts: Int64) {
        let options = wantsKeyframe ? [kVTEncodeFrameOptionKey_ForceKeyFrame: true] as CFDictionary : nil
        wantsKeyframe = false
        let status = VTCompressionSessionEncodeFrame(
            session, imageBuffer: picture, presentationTimeStamp: CMTime(value: pts, timescale: 1_000_000), duration: .invalid,
            frameProperties: options, infoFlagsOut: nil
        ) { [weak self] status, _, sample in
            guard let self else { return }
            if status != noErr { return self.onError("error \(status)") }
            if let sample { self.output(sample, pts) } // nil: dropped to keep up
        }
        if status != noErr { onError("error \(status)") }
    }

    /// Hands out what is still inside. No callbacks after this.
    func finish() {
        VTCompressionSessionCompleteFrames(session, untilPresentationTimeStamp: .invalid)
        VTCompressionSessionInvalidate(session)
    }

    private func output(_ sample: CMSampleBuffer, _ pts: Int64) {
        guard let block = sample.dataBuffer, let format = sample.formatDescription else { return }
        let info = (CMSampleBufferGetSampleAttachmentsArray(sample, createIfNecessary: false) as? [[CFString: Any]])?.first
        let key = !(info?[kCMSampleAttachmentKey_NotSync] as? Bool ?? false)
        if key {
            let p = parameterSets(format)
            if p != parameters { parameters = p; onConfig(p) }
        }
        // The one copy per frame: the resume buffer has to own it.
        var data = Data(count: block.dataLength)
        let copied = data.withUnsafeMutableBytes { CMBlockBufferCopyDataBytes(block, atOffset: 0, dataLength: $0.count, destination: $0.baseAddress!) }
        if copied == noErr && Self.toAnnexB(&data) { onFrame(key, pts, data) }
    }

    /// Replaces each unit's 4-byte length with a start code.
    static func toAnnexB(_ data: inout Data) -> Bool {
        var at = 0
        while at + 4 <= data.count {
            let n = Int(data.big(at, as: UInt32.self))
            if n == 0 || at + 4 + n > data.count { return false }
            data.replaceSubrange(data.startIndex + at ..< data.startIndex + at + 4, with: [0, 0, 0, 1])
            at += 4 + n
        }
        return at == data.count
    }

    private func parameterSets(_ f: CMFormatDescription) -> Data {
        let get = config.codec == "h265" ? CMVideoFormatDescriptionGetHEVCParameterSetAtIndex : CMVideoFormatDescriptionGetH264ParameterSetAtIndex
        var out = Data()
        var i = 0, count = 1
        while i < count {
            var p: UnsafePointer<UInt8>?
            var n = 0
            if get(f, i, &p, &n, &count, nil) != noErr { break }
            if let p { out.append(contentsOf: [0, 0, 0, 1]); out.append(p, count: n) }
            i += 1
        }
        return out
    }

    private static func type(_ codec: String) -> CMVideoCodecType { codec == "h265" ? kCMVideoCodecType_HEVC : kCMVideoCodecType_H264 }

    /// Codecs worth offering: H.264 always, H.265 only in hardware.
    static func codecs() -> [String] {
        var list: CFArray?
        VTCopyVideoEncoderList(nil, &list)
        let hevc = (list as? [[CFString: Any]] ?? []).contains {
            ($0[kVTVideoEncoderList_CodecType] as? NSNumber)?.uint32Value == kCMVideoCodecType_HEVC && $0[kVTVideoEncoderList_IsHardwareAccelerated] as? Bool == true
        }
        return hevc ? ["h264", "h265"] : ["h264"]
    }
}
