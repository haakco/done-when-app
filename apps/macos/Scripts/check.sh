#!/bin/sh
# Shared local and pre-push gate. Run from any working directory.
set -eu
cd "$(dirname "$0")/.."
expected_xcode=$(cat .xcode-version)
actual_xcode=$(xcodebuild -version | sed -n 's/^Xcode //p')
if [ "$actual_xcode" != "$expected_xcode" ]; then
    echo "Expected Xcode $expected_xcode from .xcode-version; selected Xcode is $actual_xcode." >&2
    echo "Select the project Xcode with DEVELOPER_DIR or xcode-select, or update .xcode-version when upgrading local and CI together." >&2
    exit 1
fi
echo "Using Xcode $actual_xcode"
xcrun swift --version
xcrun swift format lint --strict --parallel --recursive Package.swift Sources Tests
xcrun swift test -Xswiftc -warnings-as-errors
xcrun swift build -c release -Xswiftc -warnings-as-errors
