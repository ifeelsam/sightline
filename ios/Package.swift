// swift-tools-version:5.9
// The parts of the app that need no phone, for quick tests on a Mac: `swift test`.
// The app itself is Sightline.xcodeproj, which compiles the same files.
import PackageDescription

let package = Package(
    name: "SightlineCore",
    platforms: [.macOS(.v13), .iOS(.v16)],
    targets: [
        .target(name: "SightlineCore", path: "Sightline/Core"),
        .testTarget(name: "SightlineCoreTests", dependencies: ["SightlineCore"], path: "Tests"),
    ]
)
