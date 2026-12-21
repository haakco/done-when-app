// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "MeetingHUD",
    platforms: [.macOS(.v15)],
    products: [
        .executable(name: "MeetingHUD", targets: ["MeetingHUD"]),
        .library(name: "MeetingHUDCore", targets: ["MeetingHUDCore"]),
    ],
    dependencies: [
        .package(url: "https://github.com/jpsim/Yams.git", from: "5.1.0")
    ],
    targets: [
        .target(
            name: "MeetingHUDCore",
            dependencies: ["Yams"]
        ),
        .executableTarget(
            name: "MeetingHUD",
            dependencies: ["MeetingHUDCore"]
        ),
        .testTarget(
            name: "MeetingHUDCoreTests",
            dependencies: ["MeetingHUDCore"]
        ),
        .testTarget(
            name: "MeetingHUDTests",
            dependencies: ["MeetingHUD"]
        ),
    ],
    swiftLanguageModes: [.v6]
)
