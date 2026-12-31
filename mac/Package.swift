// swift-tools-version:5.9
// The Mac app. scripts/build.sh turns it into Sightline.app.
import PackageDescription

let package = Package(
    name: "Sightline",
    platforms: [.macOS(.v13)],
    targets: [
        .executableTarget(name: "Sightline", path: "Sources"),
        .testTarget(name: "SightlineTests", dependencies: ["Sightline"], path: "Tests"),
    ]
)
