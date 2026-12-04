#!/bin/sh
# GitStack CLI installer.
#
#   curl -fsSL https://gitstack.sh/install.sh | sh
#
# Downloads the gs binary for your OS/arch from the public release mirror,
# checks its SHA-256 checksum against the release's checksums file, and
# installs it to a directory on your PATH.
#
# The checksums file is what gs update trusts: it carries a minisign
# signature from a GitStack release key. This script checks that signature
# when it can, with minisign or with OpenSSL 3 (which has Ed25519 and
# BLAKE2b), and refuses a release whose signature is missing or wrong.
# Stock macOS has neither (its openssl is LibreSSL), so there the script
# checks only the checksum, which proves the archive matches the checksums
# file but not who published them, and says so. Set
# GITSTACK_INSTALL_REQUIRE_SIGNATURE=1 to refuse instead.
#
# When run from a terminal, the script asks where to install and offers to add
# that directory to your PATH. Without a terminal (CI, provisioning) it uses
# the defaults below and prints instructions instead of prompting.
#
# Environment overrides (each skips the matching prompt):
#   GITSTACK_VERSION      Tag to install (e.g. v1.2.3). Default: latest release.
#   GITSTACK_INSTALL_DIR  Where to install gs. Default: ~/.local/bin.
#   GITSTACK_MODIFY_PATH  1 = append the install dir to your shell rc file,
#                         0 = never touch rc files, just print instructions.
#   GITSTACK_INSTALL_REQUIRE_SIGNATURE
#                         1 = refuse to install when neither minisign nor
#                         OpenSSL 3 is here to check the release signature.
#   GITSTACK_INSTALL_BASE_URL
#                         For tests only: download <url>/<tag>/<file>
#                         instead of from the GitHub release.
#
# The whole script is one function, called on the last line, so a download
# cut off partway runs nothing.

set -eu

REPO="alethi-dev/gitstack-releases"
BINARY="gs"
DEFAULT_DIR="${HOME}/.local/bin"
SYSTEM_DIR="/usr/local/bin"

# The minisign public keys a release's checksums file must be signed by,
# space-separated: the signing keys of the release key list compiled into
# gs (release/keys.json). marketing/install_test.go keeps them equal, so a
# key rotation updates this line too.
SIGNING_KEYS="RWSWpU2cUXaJ85zkLLOefNq8y6JTDRaOFLr27NowhustDDhBd3fei/VE"

info() { printf '%s\n' "$*" >&2; }
err() { printf 'error: %s\n' "$*" >&2; exit 1; }

need() { command -v "$1" >/dev/null 2>&1 || err "required command not found: $1"; }

# ask "prompt" "default" -> sets $answer
ask() {
  printf '%s' "$1" > /dev/tty
  read -r answer < /dev/tty || answer=""
  [ -n "$answer" ] || answer="$2"
}

# Signature checking. A minisign signature file is four lines: an untrusted
# comment, base64 of the signature (2-byte algorithm, 8-byte key id, 64-byte
# Ed25519 signature), "trusted comment: <text>", and base64 of the global
# signature (Ed25519 over the signature bytes followed by <text>). Algorithm
# "ED" signs the BLAKE2b-512 hash of the file (minisign's default since
# 0.11, and what the release signs with), "Ed" the file itself. A public key
# is base64 of "Ed", the 8-byte key id and the 32-byte Ed25519 key.

# pick_verifier -> sets $verifier to minisign, openssl or "" (none).
pick_verifier() {
  verifier=""
  if command -v minisign >/dev/null 2>&1; then
    verifier=minisign
    return 0
  fi
  command -v openssl >/dev/null 2>&1 || return 0
  # LibreSSL (macOS's openssl) has no Ed25519 or BLAKE2b, and OpenSSL
  # before 3.0 has no pkeyutl -rawin, which Ed25519 needs.
  case "$(openssl version 2>/dev/null)" in
    "OpenSSL "[3-9].* | "OpenSSL "[1-9][0-9]*) ;;
    *) return 0 ;;
  esac
  openssl dgst -blake2b512 -binary /dev/null >/dev/null 2>&1 || return 0
  command -v od >/dev/null 2>&1 && command -v dd >/dev/null 2>&1 || return 0
  verifier=openssl
}

b64decode() { openssl base64 -d -A; }
tohex() { od -An -v -tx1 | tr -d ' \n'; }
# bytes file skip count: count bytes of file from offset skip.
bytes() { dd if="$1" bs=1 skip="$2" count="$3" 2>/dev/null; }
size() { wc -c < "$1" | tr -d ' '; }

# openssl_verify file sigfile key workdir: 0 when key signed file.
openssl_verify() {
  f="$1" sigfile="$2" key="$3" d="$4"
  # The key: algorithm Ed, then a DER SubjectPublicKeyInfo for Ed25519.
  printf '%s' "$key" | b64decode > "${d}/key.bin" 2>/dev/null || return 1
  [ "$(size "${d}/key.bin")" = 42 ] || return 1
  [ "$(bytes "${d}/key.bin" 0 2 | tohex)" = 4564 ] || return 1
  printf '\060\052\060\005\006\003\053\145\160\003\041\000' > "${d}/key.der"
  bytes "${d}/key.bin" 10 32 >> "${d}/key.der"
  openssl pkey -pubin -inform DER -in "${d}/key.der" -out "${d}/key.pem" 2>/dev/null || return 1

  # The signature, signed by this key.
  sed -n 2p "$sigfile" | b64decode > "${d}/sig.bin" 2>/dev/null || return 1
  [ "$(size "${d}/sig.bin")" = 74 ] || return 1
  [ "$(bytes "${d}/sig.bin" 2 8 | tohex)" = "$(bytes "${d}/key.bin" 2 8 | tohex)" ] || return 1
  bytes "${d}/sig.bin" 10 64 > "${d}/sig.raw"
  case "$(bytes "${d}/sig.bin" 0 2 | tohex)" in
    4544) openssl dgst -blake2b512 -binary "$f" > "${d}/msg" 2>/dev/null || return 1 ;;
    4564) cp "$f" "${d}/msg" ;;
    *) return 1 ;;
  esac
  openssl pkeyutl -verify -pubin -inkey "${d}/key.pem" -rawin \
    -in "${d}/msg" -sigfile "${d}/sig.raw" >/dev/null 2>&1 || return 1

  # The global signature, over the signature and the trusted comment.
  comment="$(sed -n 3p "$sigfile")"
  case "$comment" in
    "trusted comment: "*) comment="${comment#trusted comment: }" ;;
    *) return 1 ;;
  esac
  sed -n 4p "$sigfile" | b64decode > "${d}/global.raw" 2>/dev/null || return 1
  [ "$(size "${d}/global.raw")" = 64 ] || return 1
  { cat "${d}/sig.raw"; printf '%s' "$comment"; } > "${d}/global.msg"
  openssl pkeyutl -verify -pubin -inkey "${d}/key.pem" -rawin \
    -in "${d}/global.msg" -sigfile "${d}/global.raw" >/dev/null 2>&1 || return 1
}

# signed_by_release_key file sigfile workdir: 0 when one of SIGNING_KEYS
# signed file, using $verifier.
signed_by_release_key() {
  for k in $SIGNING_KEYS; do
    case "$verifier" in
      minisign)
        minisign -V -q -P "$k" -m "$1" -x "$2" >/dev/null 2>&1 && return 0 ;;
      openssl)
        mkdir -p "$3"
        openssl_verify "$1" "$2" "$k" "$3" && return 0 ;;
    esac
  done
  return 1
}

# Install, using sudo only if we can't write to the target directory.
install_to() {
  target="$1"
  if [ -w "$target" ] || { [ ! -e "$target" ] && [ -w "$(dirname "$target")" ]; }; then
    mv "${tmp}/${BINARY}" "${target}/${BINARY}"
  else
    info "Elevated permissions needed to write to ${target}."
    sudo mv "${tmp}/${BINARY}" "${target}/${BINARY}"
  fi
}

on_path() {
  case ":${PATH}:" in
    *":$1:"*) return 0 ;;
    *) return 1 ;;
  esac
}

main() {
  need uname
  need tar

  # Prompts read and write the terminal directly so they work when the script
  # itself arrives on stdin (curl | sh). No usable terminal means no prompts.
  # The probe opens /dev/tty in a subshell: a failed redirection on ":", a
  # special builtin, exits a POSIX shell (dash, bash --posix) outright.
  if [ -c /dev/tty ] && ( : < /dev/tty ) 2>/dev/null; then
    interactive=1
  else
    interactive=0
  fi

  # Prefer curl, fall back to wget.
  if command -v curl >/dev/null 2>&1; then
    http_get() { curl -fsSL "$1"; }
    http_download() { curl -fsSL -o "$2" "$1"; }
  elif command -v wget >/dev/null 2>&1; then
    http_get() { wget -qO- "$1"; }
    http_download() { wget -qO "$2" "$1"; }
  else
    err "need curl or wget to download files"
  fi

  if command -v sha256sum >/dev/null 2>&1; then
    sha256() { sha256sum "$1" | cut -d' ' -f1; }
  elif command -v shasum >/dev/null 2>&1; then
    sha256() { shasum -a 256 "$1" | cut -d' ' -f1; }
  else
    err "need sha256sum or shasum to verify the download"
  fi

  pick_verifier
  if [ -z "$verifier" ] && [ "${GITSTACK_INSTALL_REQUIRE_SIGNATURE:-0}" = 1 ]; then
    err "GITSTACK_INSTALL_REQUIRE_SIGNATURE is set, but there is no minisign or OpenSSL 3 here to check the release signature (install minisign, then run this again)"
  fi

  # Detect OS.
  os="$(uname -s | tr '[:upper:]' '[:lower:]')"
  case "$os" in
    linux) os="linux" ;;
    darwin) os="darwin" ;;
    *) err "unsupported OS: $os (this installer supports linux and darwin; Windows users should use Scoop)" ;;
  esac

  # Detect architecture and map to goreleaser's naming.
  arch="$(uname -m)"
  case "$arch" in
    x86_64 | amd64) arch="amd64" ;;
    aarch64 | arm64) arch="arm64" ;;
    *) err "unsupported architecture: $arch (supported: amd64, arm64)" ;;
  esac

  # Pick the install directory: env override, then interactive choice, then the
  # per-user default. Only /usr/local/bin should ever need sudo.
  INSTALL_DIR="${GITSTACK_INSTALL_DIR:-}"
  if [ -z "$INSTALL_DIR" ] && [ "$interactive" = 1 ]; then
    info "Where should ${BINARY} be installed?"
    info "  1) ${DEFAULT_DIR} (default, no sudo needed)"
    info "  2) ${SYSTEM_DIR} (system-wide, may need sudo)"
    ask "Choice [1/2, or an absolute path]: " "1"
    case "$answer" in
      1) INSTALL_DIR="$DEFAULT_DIR" ;;
      2) INSTALL_DIR="$SYSTEM_DIR" ;;
      /*) INSTALL_DIR="$answer" ;;
      *) err "unrecognized choice: ${answer} (expected 1, 2, or an absolute path)" ;;
    esac
  fi
  INSTALL_DIR="${INSTALL_DIR:-$DEFAULT_DIR}"

  # Resolve the version to install.
  tag="${GITSTACK_VERSION:-}"
  if [ -z "$tag" ]; then
    info "Resolving latest release..."
    tag="$(http_get "https://api.github.com/repos/${REPO}/releases/latest" \
      | grep '"tag_name"' | head -n1 | cut -d'"' -f4)"
    [ -n "$tag" ] || err "could not determine latest release tag"
  fi

  # Artifact filenames drop the leading v (e.g. tag v1.2.3 -> gitstack_1.2.3_...).
  version="${tag#v}"
  archive="gitstack_${version}_${os}_${arch}.tar.gz"
  checksums="gitstack_${version}_checksums.txt"
  if [ -n "${GITSTACK_INSTALL_BASE_URL:-}" ]; then
    base="${GITSTACK_INSTALL_BASE_URL%/}/${tag}"
  else
    base="https://github.com/${REPO}/releases/download/${tag}"
  fi

  info "Installing gs ${tag} (${os}/${arch}) to ${INSTALL_DIR}"

  # Work in a self-cleaning temp directory.
  tmp="$(mktemp -d 2>/dev/null || mktemp -d -t gs-install)"
  trap 'rm -rf "$tmp"' EXIT INT TERM

  http_download "${base}/${checksums}" "${tmp}/${checksums}" \
    || err "failed to download ${checksums}: is ${tag} published?"

  # The checksums file must carry a release key's signature, when there is
  # a tool here to check it.
  if [ -n "$verifier" ]; then
    info "Checking the release signature..."
    http_download "${base}/${checksums}.minisig" "${tmp}/${checksums}.minisig" \
      || err "failed to download ${checksums}.minisig; refusing a release without its signature"
    signed_by_release_key "${tmp}/${checksums}" "${tmp}/${checksums}.minisig" "${tmp}/sig" \
      || err "${checksums} is not signed by a GitStack release key; refusing to install (if this script is a saved copy, get the current one from https://gitstack.sh/install.sh; if GITSTACK_VERSION names an older release, its key may be retired, so install a newer one)"
    info "Signature OK: signed by a GitStack release key."
  fi

  info "Downloading ${archive}..."
  http_download "${base}/${archive}" "${tmp}/${archive}" \
    || err "failed to download ${archive}: is ${tag} published for ${os}/${arch}?"

  info "Verifying checksum..."
  want="$(grep " ${archive}\$" "${tmp}/${checksums}" | cut -d' ' -f1)"
  [ -n "$want" ] || err "no checksum found for ${archive}"
  got="$(sha256 "${tmp}/${archive}")"
  [ "$want" = "$got" ] || err "checksum mismatch for ${archive} (want ${want}, got ${got})"

  if [ -z "$verifier" ]; then
    info "Note: checked the SHA-256 checksum only. There is no minisign or OpenSSL 3 here to check the release signature."
    info "To check it, install minisign and run this again."
    info "Set GITSTACK_INSTALL_REQUIRE_SIGNATURE=1 to refuse an install whose signature cannot be checked."
  fi

  # Extract the binary.
  info "Extracting..."
  tar -xzf "${tmp}/${archive}" -C "$tmp"
  [ -f "${tmp}/${BINARY}" ] || err "binary ${BINARY} not found in archive"
  chmod +x "${tmp}/${BINARY}"

  if [ ! -d "$INSTALL_DIR" ]; then
    mkdir -p "$INSTALL_DIR" 2>/dev/null || sudo mkdir -p "$INSTALL_DIR"
  fi
  install_to "$INSTALL_DIR"

  info ""
  info "Installed ${BINARY} to ${INSTALL_DIR}/${BINARY}"

  # Write $HOME-relative paths with a literal $HOME so the rc line survives
  # home directory moves and reads naturally.
  case "$INSTALL_DIR" in
    "$HOME"/*) display_dir="\$HOME${INSTALL_DIR#"$HOME"}" ;;
    *) display_dir="$INSTALL_DIR" ;;
  esac

  shell_name="$(basename "${SHELL:-sh}")"
  case "$shell_name" in
    zsh)
      rc_file="${ZDOTDIR:-$HOME}/.zshrc"
      path_line="export PATH=\"${display_dir}:\$PATH\""
      ;;
    bash)
      if [ "$os" = "darwin" ]; then rc_file="${HOME}/.bash_profile"; else rc_file="${HOME}/.bashrc"; fi
      path_line="export PATH=\"${display_dir}:\$PATH\""
      ;;
    fish)
      rc_file="${HOME}/.config/fish/config.fish"
      path_line="fish_add_path ${display_dir}"
      ;;
    *)
      rc_file=""
      path_line="export PATH=\"${display_dir}:\$PATH\""
      ;;
  esac

  # If the install dir is already on PATH we are done. Otherwise offer to add
  # it to the user's shell rc file, or print the line to add.
  if on_path "$INSTALL_DIR"; then
    info "Run 'gs version' to get started."
  else
    info "Note: ${INSTALL_DIR} is not on your PATH."
    modify="${GITSTACK_MODIFY_PATH:-}"
    if [ -z "$modify" ] && [ "$interactive" = 1 ] && [ -n "$rc_file" ]; then
      ask "Add it to your PATH in ${rc_file}? [y/N] " "n"
      case "$answer" in
        y | Y | yes | YES) modify=1 ;;
        *) modify=0 ;;
      esac
    fi
    if [ "${modify:-0}" = "1" ] && [ -n "$rc_file" ]; then
      if grep -qsF -- "$path_line" "$rc_file"; then
        info "${rc_file} already has that PATH entry."
      else
        [ -d "$(dirname "$rc_file")" ] || mkdir -p "$(dirname "$rc_file")"
        printf '\n# Added by the GitStack installer\n%s\n' "$path_line" >> "$rc_file"
        info "Added to ${rc_file}."
      fi
      info "Restart your shell (or run the line below), then run 'gs version':"
      info "  ${path_line}"
    else
      info "Add it to your PATH with:"
      info "  ${path_line}"
      [ -n "$rc_file" ] && info "Put that line in ${rc_file} to make it permanent."
      info "Then run 'gs version' to get started."
    fi
  fi
}

main "$@"
