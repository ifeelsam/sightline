import AVFoundation

/// One running camera. After `onTrouble` with a message the picture may come
/// back by itself (a phone call ended): then it is called with nil. After
/// `onLost` make a new one.
final class Camera: NSObject, PictureSource, AVCaptureVideoDataOutputSampleBufferDelegate, AVCapturePhotoCaptureDelegate {
    private let queue: DispatchQueue
    private let device: AVCaptureDevice
    private let session = AVCaptureSession()
    private let pictures = AVCaptureVideoDataOutput()
    private let photos = AVCapturePhotoOutput()
    private let onPicture: (CVPixelBuffer, Int64) -> Void
    private var settings: StreamSettings
    private var held = 0
    private var waiting: [(Data?, String?) -> Void] = []
    private var watching: [NSObjectProtocol] = []

    init(_ queue: DispatchQueue, _ s: StreamSettings, size: String, held: Int, onPicture: @escaping (CVPixelBuffer, Int64) -> Void,
         onTrouble: @escaping (String?) -> Void, onLost: @escaping (String) -> Void) throws {
        guard let d = AVCaptureDevice(uniqueID: s.cameraID), let format = Self.format(d, size, s.fps) else { throw LinkError("it cannot do \(size) at \(s.fps) fps") }
        self.queue = queue
        self.onPicture = onPicture
        device = d
        settings = s
        self.held = held
        super.init()

        let input = try AVCaptureDeviceInput(device: d)
        session.beginConfiguration()
        session.sessionPreset = .inputPriority
        session.automaticallyConfiguresCaptureDeviceForWideColor = false // players expect plain Rec. 709
        session.automaticallyConfiguresApplicationAudioSession = false // the sound has its own session
        guard session.canAddInput(input) else { throw LinkError("it is in use") }
        session.addInput(input)
        pictures.videoSettings = [kCVPixelBufferPixelFormatTypeKey as String: kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange]
        pictures.alwaysDiscardsLateVideoFrames = true
        pictures.setSampleBufferDelegate(self, queue: queue)
        guard session.canAddOutput(pictures) else { throw LinkError("it gives no picture") }
        session.addOutput(pictures)
        if session.canAddOutput(photos) { session.addOutput(photos) }

        try d.lockForConfiguration()
        d.activeFormat = format
        d.activeVideoMinFrameDuration = CMTime(value: 1, timescale: CMTimeScale(s.fps))
        d.activeVideoMaxFrameDuration = d.activeVideoMinFrameDuration
        d.unlockForConfiguration()
        if let biggest = format.supportedMaxPhotoDimensions.last { photos.maxPhotoDimensions = biggest }
        turn(held)
        session.commitConfiguration()

        func watch(_ name: Notification.Name, _ run: @escaping (Notification) -> Void) {
            watching.append(NotificationCenter.default.addObserver(forName: name, object: session, queue: nil) { n in queue.async { run(n) } })
        }
        watch(.AVCaptureSessionWasInterrupted) { n in
            let why = (n.userInfo?[AVCaptureSessionInterruptionReasonKey] as? Int).flatMap(AVCaptureSession.InterruptionReason.init)
            onTrouble(why == .videoDeviceNotAvailableDueToSystemPressure ? "The phone is too hot for the camera" : "Another app is using the camera")
        }
        watch(.AVCaptureSessionInterruptionEnded) { _ in onTrouble(nil) }
        watch(.AVCaptureSessionRuntimeError) { n in
            onLost("The camera stopped: \((n.userInfo?[AVCaptureSessionErrorKey] as? Error)?.localizedDescription ?? "unknown error")")
        }
        session.startRunning()
        apply(s, focusAt: nil)
    }

    func stop() {
        watching.forEach(NotificationCenter.default.removeObserver)
        pictures.setSampleBufferDelegate(nil, queue: nil)
        session.stopRunning()
        answerPhotos(nil, "The camera was switched")
    }

    func captureOutput(_ output: AVCaptureOutput, didOutput sample: CMSampleBuffer, from connection: AVCaptureConnection) {
        if let b = sample.imageBuffer { onPicture(b, hostMicroseconds(sample.presentationTimeStamp, session)) }
    }

    /// The hardware turns the picture, so it always leaves here upright.
    func turn(_ held: Int) {
        self.held = held
        guard let c = pictures.connection(with: .video) else { return }
        if c.isVideoOrientationSupported { c.videoOrientation = orientation }
        if c.isVideoMirroringSupported { c.automaticallyAdjustsVideoMirroring = false; c.isVideoMirrored = false }
    }

    private var orientation: AVCaptureVideoOrientation {
        switch held { case 90: .landscapeLeft; case 180: .portraitUpsideDown; case 270: .landscapeRight; default: .portrait }
    }

    func apply(_ s: StreamSettings, focusAt point: CGPoint?) {
        let old = settings
        settings = s
        guard (try? device.lockForConfiguration()) != nil else { return }
        defer { device.unlockForConfiguration() }
        device.videoZoomFactor = clamp(s.zoom, device.minAvailableVideoZoomFactor...min(device.maxAvailableVideoZoomFactor, device.activeFormat.videoMaxZoomFactor))
        if device.hasTorch {
            let mode: AVCaptureDevice.TorchMode = s.torch ? .on : .off
            if device.torchMode != mode && device.isTorchModeSupported(mode) { device.torchMode = mode }
        }

        if let point {
            if device.isFocusPointOfInterestSupported { device.focusPointOfInterest = point }
            if device.isExposurePointOfInterestSupported && !s.aeLock { device.exposurePointOfInterest = point }
        } else if s.focusMode == "continuous" && old.focusMode != "continuous" {
            let middle = CGPoint(x: 0.5, y: 0.5)
            if device.isFocusPointOfInterestSupported { device.focusPointOfInterest = middle }
            if device.isExposurePointOfInterestSupported { device.exposurePointOfInterest = middle }
        }
        switch s.focusMode {
        case "manual" where device.isLockingFocusWithCustomLensPositionSupported:
            device.setFocusModeLocked(lensPosition: Float(1 - s.focusDistance)) // 1 is far away
        case "auto": if point != nil || old.focusMode != "auto", device.isFocusModeSupported(.autoFocus) { device.focusMode = .autoFocus }
        case "locked": if device.isFocusModeSupported(.locked) { device.focusMode = .locked }
        case "continuous": if device.isFocusModeSupported(.continuousAutoFocus) { device.focusMode = .continuousAutoFocus }
        default: break
        }
        let exposure: AVCaptureDevice.ExposureMode = s.aeLock ? .locked : .continuousAutoExposure
        if device.isExposureModeSupported(exposure) { device.exposureMode = exposure }
        device.setExposureTargetBias(clamp(Float(s.ev), device.minExposureTargetBias...device.maxExposureTargetBias))
        let white: AVCaptureDevice.WhiteBalanceMode = s.awbLock ? .locked : .continuousAutoWhiteBalance
        if device.isWhiteBalanceModeSupported(white) { device.whiteBalanceMode = white }
        if let c = pictures.connection(with: .video), c.isVideoStabilizationSupported {
            let mode: AVCaptureVideoStabilizationMode = s.stabilization ? .standard : .off
            if c.preferredVideoStabilizationMode != mode { c.preferredVideoStabilizationMode = mode }
        }
    }

    // MARK: photos

    func photo(_ done: @escaping (Data?, String?) -> Void) {
        guard let c = photos.connection(with: .video), c.isActive else { return done(nil, "This camera cannot take photos while streaming") }
        if c.isVideoOrientationSupported { c.videoOrientation = orientation }
        waiting.append(done)
        let s = AVCapturePhotoSettings(format: [AVVideoCodecKey: AVVideoCodecType.jpeg])
        s.maxPhotoDimensions = photos.maxPhotoDimensions
        photos.capturePhoto(with: s, delegate: self)
    }

    func photoOutput(_ output: AVCapturePhotoOutput, didFinishProcessingPhoto photo: AVCapturePhoto, error: Error?) {
        let jpeg = photo.fileDataRepresentation()
        queue.async { self.answerPhotos(jpeg, jpeg == nil ? "The photo failed: \(error?.localizedDescription ?? "unknown error")" : nil) }
    }

    private func answerPhotos(_ jpeg: Data?, _ why: String?) {
        let w = waiting
        waiting = []
        w.forEach { $0(jpeg, why) }
    }

    // MARK: what this phone can do

    private static let sizes = ["3840x2160", "1920x1080", "1280x720", "960x540", "640x480"]
    private static let rates = [24, 25, 30, 60]

    private static func formats(_ d: AVCaptureDevice, _ size: String, _ fps: Int) -> [AVCaptureDevice.Format] {
        let want = dimensions(size)
        return d.formats.filter { f in
            let have = CMVideoFormatDescriptionGetDimensions(f.formatDescription)
            return Int(have.width) == want.w && Int(have.height) == want.h
                && f.formatDescription.mediaSubType.rawValue == kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
                && f.videoSupportedFrameRateRanges.contains { $0.minFrameRate <= Double(fps) && Double(fps) <= $0.maxFrameRate + 0.01 }
        }
    }

    /// Full sensor readout before slow-motion formats, which are noisier and cropped.
    private static func format(_ d: AVCaptureDevice, _ size: String, _ fps: Int) -> AVCaptureDevice.Format? {
        func top(_ f: AVCaptureDevice.Format) -> Double { f.videoSupportedFrameRateRanges.map(\.maxFrameRate).max() ?? 0 }
        return formats(d, size, fps).min { ($0.isVideoBinned ? 1 : 0, top($0)) < ($1.isVideoBinned ? 1 : 0, top($1)) }
    }

    static func caps() -> Caps {
        let kinds: [AVCaptureDevice.DeviceType] = [.builtInWideAngleCamera, .builtInUltraWideCamera, .builtInTelephotoCamera]
        let lens = [kinds[1]: " ultra wide", kinds[2]: " telephoto"]
        let found = AVCaptureDevice.DiscoverySession(deviceTypes: kinds, mediaType: .video, position: .unspecified).devices
        let cameras = found.compactMap { d -> CameraInfo? in
            let all = sizes.compactMap { s in rates.last { !formats(d, s, $0).isEmpty }.map { (name: s, fps: $0) } }
            guard let top = all.map(\.fps).max() else { return nil }
            let front = d.position == .front
            var focus: [String] = []
            if d.isFocusModeSupported(.continuousAutoFocus) { focus.append("continuous") }
            if d.isFocusModeSupported(.autoFocus) { focus += ["auto", "locked"] }
            let manual = d.isLockingFocusWithCustomLensPositionSupported
            if manual { focus.append("manual") }
            return CameraInfo(
                id: d.uniqueID, facing: front ? "front" : "back", name: (front ? "Front" : "Back") + (lens[d.deviceType] ?? ""),
                sizes: all, fps: rates.filter { r in r <= top && all.contains { !formats(d, $0.name, r).isEmpty } },
                zoom: 1...max(1, min(10, Double(d.maxAvailableVideoZoomFactor))), torch: d.hasTorch, focusModes: focus.isEmpty ? ["fixed"] : focus,
                minFocusDistance: manual ? 1 : 0, ev: Double(max(d.minExposureTargetBias, -8))...Double(min(d.maxExposureTargetBias, 8)),
                awbLock: d.isWhiteBalanceModeSupported(.locked), stabilization: d.formats.contains { $0.isVideoStabilizationModeSupported(.standard) })
        }
        return Caps(cameras: cameras, codecs: VideoEncoder.codecs())
    }
}
