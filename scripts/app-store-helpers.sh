#!/bin/zsh
set -euo pipefail
root="${SRCROOT}/../.."
bin="${TARGET_BUILD_DIR}/${UNLOCALIZED_RESOURCES_FOLDER_PATH}/bin"
mkdir -p "$bin"
cd "$root"
CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 CC=/usr/bin/clang \
    CGO_CFLAGS="-target arm64-apple-macos13.0" CGO_LDFLAGS="-target arm64-apple-macos13.0" \
    GOCACHE="${DERIVED_FILE_DIR}/go-cache" \
    go build -tags appstore -trimpath -ldflags "-s -w -X main.Version=${MARKETING_VERSION}" -o "$bin/kobashi-arm64" ./cmd/kobashi
# App-scoped bookmarks require the helper's designated requirement to match the parent app.
/usr/bin/codesign --force --identifier "${PRODUCT_BUNDLE_IDENTIFIER}" --sign "${EXPANDED_CODE_SIGN_IDENTITY:--}" \
    --entitlements "${SRCROOT}/Helper.entitlements" "$bin/kobashi-arm64"
