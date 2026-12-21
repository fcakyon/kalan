#!/usr/bin/env bash
set -euo pipefail
export COPYFILE_DISABLE=1

tag=${1:?usage: build.sh vX.Y.Z output-directory}
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "Expected vX.Y.Z" >&2; exit 1; }
version=${tag#v}
repo=https://github.com/fcakyon/kalan
base=$repo/releases/download/$tag
mkdir "$2"
out=$(cd "$2" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
pkg=$tmp/package
mkdir "$pkg"
cp LICENSE packaging/kalan.cjs "$pkg"

for os in darwin linux windows; do
  for arch in amd64 arm64; do
    target=$os-$arch
    exe=$pkg/$target/kalan
    if [[ $os == windows ]]; then exe+=.exe; fi
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
      -ldflags "-s -w -X github.com/fcakyon/kalan.Version=$version" -o "$exe" ./cmd/kalan
    if [[ $os == windows ]]; then
      zip -jq "$out/kalan-$target.zip" "$exe" LICENSE
    else
      tar -czf "$out/kalan-$target.tar.gz" LICENSE -C "$pkg/$target" kalan
    fi
  done
done

jq --arg version "$version" '.version = $version' extension/manifest.json >"$tmp/manifest.json"
zip -jq -MM "$out/kalan-extension.zip" "$tmp/manifest.json" extension/{popup.html,popup.js,reader.js}
cat >"$pkg/package.json" <<JSON
{
  "name": "kalan",
  "version": "$version",
  "description": "Check AI usage, reset times and subscription credits",
  "license": "MIT",
  "repository": "github:fcakyon/kalan",
  "bin": { "kalan": "kalan.cjs" },
  "os": ["darwin", "linux", "win32"],
  "cpu": ["arm64", "x64"]
}
JSON
tar -czf "$out/kalan-npm.tgz" -C "$tmp" package

cd "$out"
sha() { shasum -a 256 "$1" | cut -d' ' -f1; }
cat >kalan.rb <<RUBY
class Kalan < Formula
  desc "Check AI usage, reset times and subscription credits"
  homepage "$repo"
  version "$version"
  license "MIT"
RUBY
for os in darwin linux; do
  cat >>kalan.rb <<RUBY

  on_${os/darwin/macos} do
    on_arm do
      url "$base/kalan-$os-arm64.tar.gz"
      sha256 "$(sha "kalan-$os-arm64.tar.gz")"
    end
    on_intel do
      url "$base/kalan-$os-amd64.tar.gz"
      sha256 "$(sha "kalan-$os-amd64.tar.gz")"
    end
  end
RUBY
done
cat >>kalan.rb <<'RUBY'

  def install
    bin.install "kalan"
  end
end
RUBY

cat >kalan.json <<JSON
{
  "version": "$version",
  "homepage": "$repo",
  "license": "MIT",
  "architecture": {
    "64bit": { "url": "$base/kalan-windows-amd64.zip", "hash": "$(sha kalan-windows-amd64.zip)" },
    "arm64": { "url": "$base/kalan-windows-arm64.zip", "hash": "$(sha kalan-windows-arm64.zip)" }
  },
  "bin": "kalan.exe"
}
JSON
shasum -a 256 kalan* > checksums.txt
