#!/usr/bin/env sh
set -eu

die() {
  printf '%s\n' "$*" >&2
  exit 1
}

main() {
  repo="https://github.com/fcakyon/kalan/releases"
  version="${KALAN_VERSION:-latest}"
  install_dir="${KALAN_INSTALL_DIR:-${HOME}/.local/bin}"
  while [ "${install_dir%/}" != "$install_dir" ] && [ "$install_dir" != "/" ]; do
    install_dir="${install_dir%/}"
  done

  case "$version" in
    latest) base="$repo/latest/download" ;;
    v[0-9]*.[0-9]*.[0-9]*)
      case "${version#v}" in
        *[!0-9.]* | *.*.*.* | *..* | .* | *.) die "Expected KALAN_VERSION like v0.2.0" ;;
      esac
      base="$repo/download/$version"
      ;;
    *) die "Expected KALAN_VERSION like v0.2.0" ;;
  esac

  sys="$(uname -sm)"
  case "${sys% *}" in
    Darwin) os="darwin" ;;
    Linux) os="linux" ;;
    *) die "Unsupported OS: ${sys% *}. Use install.ps1 on Windows." ;;
  esac

  case "${sys#* }" in
    arm64 | aarch64) arch="arm64" ;;
    x86_64 | amd64) arch="amd64" ;;
    *) die "Unsupported architecture: ${sys#* }" ;;
  esac

  if command -v sha256sum > /dev/null 2>&1; then
    hash_cmd="sha256sum"
  elif command -v shasum > /dev/null 2>&1; then
    hash_cmd="shasum"
  else
    die "sha256sum or shasum is required to verify the download"
  fi

  archive="kalan-${os}-${arch}.tar.gz"
  tmp=""
  staging=""
  trap 'rm -rf ${tmp:+"$tmp"} ${staging:+"$staging"}' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

  tmp="$(mktemp -d)"
  curl -fsSL "$base/checksums.txt" -o "$tmp/checksums.txt"

  expected="$(awk -v f="$archive" '$2 == f { print $1; exit }' "$tmp/checksums.txt")"
  if [ -z "$expected" ]; then
    die "Checksum entry missing for $archive"
  fi

  curl -fsSL "$base/$archive" -o "$tmp/$archive"
  if [ "$hash_cmd" = "sha256sum" ]; then
    sum="$(sha256sum "$tmp/$archive")"
  else
    sum="$(shasum -a 256 "$tmp/$archive")"
  fi
  actual="${sum%% *}"

  if [ "$actual" != "$expected" ]; then
    die "Checksum mismatch for $archive"
  fi

  mkdir -p "$install_dir"
  staging="$(mktemp "$install_dir/.kalan.tmp.XXXXXX")"
  tar -xOzf "$tmp/$archive" kalan > "$staging"
  chmod 755 "$staging"
  mv -f "$staging" "$install_dir/kalan"
  staging=""

  printf 'Installed %s to %s\n' "$("$install_dir/kalan" --version)" "$install_dir/kalan"
  case ":${PATH-}:" in
    *":$install_dir:"*) ;;
    *) printf 'Add %s to your PATH to run kalan.\n' "$install_dir" ;;
  esac
}

main "$@"
