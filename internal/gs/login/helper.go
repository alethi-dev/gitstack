package login

import (
	"bufio"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// helperFormat numbers the credential helper script's behavior. Raise it
// whenever helperScript changes in a way installed copies must pick up. An
// installed copy with no format line is format 1. No gs of this format or
// newer, at login (installHelperScript) or on any run (UpgradeHelperScript),
// replaces a helper of a higher format. gs releases from before the format
// line rewrite the helper at every login; the next run of a newer gs
// restores it (UpgradeHelperScript).
const helperFormat = 2

// helperFormatPrefix starts the line that records the script's format.
const helperFormatPrefix = "# gs-credential-helper-format: "

// helperScript is the git credential helper every login installs at
// ~/.config/gs/credential-helper.sh. git lists it under
// credential.<server>.helper for each server gs signed in to, and those
// entries outlive a later login elsewhere, so the script cannot trust that
// git asks only about the server of the profile it would answer with. It
// reads the request git sends on stdin and answers only with a profile whose
// server has the request's protocol and host (port included, a default port
// equal to none, case ignored). The path is not compared: git sends it only
// under credential.useHttpPath.
//
// Which profile answers:
//   - GS_PROFILE set (gs exports the profile it resolved before it runs
//     git): that profile, and only when its server matches.
//   - GS_PROFILE unset (raw git): the default profile when its server
//     matches; otherwise the one named profile whose server matches. When
//     several do, it answers with none rather than guess.
//
// A profile counts only while signed in (a non-empty token file). The
// profile name is checked against ValidateProfileName's rule, and anything
// unexpected fails closed with no output. POSIX sh only: it runs under
// whatever /bin/sh the machine has.
var helperScript = `#!/bin/sh
# gs credential helper. gs rewrites this file; edits do not survive.
` + helperFormatPrefix + strconv.Itoa(helperFormat) + `
#
# git runs it for each server gs signed in to and sends the request on
# stdin. It answers only with a profile whose server has the request's
# protocol and host, so a token never goes to another server. With
# GS_PROFILE set (gs sets it for the git it runs), only that profile
# answers. Without it (raw git), the default profile answers when its
# server matches, else the one named profile that does; with several,
# none does.
[ "$1" = get ] || exit 0
d="$HOME/.config/gs"

lower() { printf '%s' "$1" | tr '[:upper:]' '[:lower:]'; }

# origin SCHEME HOST: scheme://host[:port], lowercase, default port dropped.
origin() {
  o=$(lower "$1://$2")
  case "$o" in
    https://*:443) o=${o%:443} ;;
    http://*:80) o=${o%:80} ;;
  esac
  printf '%s' "$o"
}

# valid NAME: NAME follows gs's profile name rule.
valid() {
  case "$1" in
    ''|[!A-Za-z0-9]*|*[!A-Za-z0-9._-]*) return 1 ;;
  esac
  return 0
}

# server_origin DIR: the origin of the server DIR/config.toml names.
server_origin() {
  [ -r "$1/config.toml" ] || return 1
  while IFS= read -r l || [ -n "$l" ]; do
    case "$l" in
      '['*) return 1 ;;
      *=*) ;;
      *) continue ;;
    esac
    k=$(printf '%s' "${l%%=*}" | tr -d ' \t')
    [ "$k" = server ] || continue
    v=${l#*=}
    v=$(printf '%s' "${v%%#*}" | tr -d " \t\"'")
    case "$v" in
      *://*) ;;
      *) return 1 ;;
    esac
    h=${v#*://}
    h=${h%%/*}
    h=${h##*@}
    origin "${v%%://*}" "$h"
    return 0
  done < "$1/config.toml"
  return 1
}

# matches DIR: DIR is a signed-in profile whose server is the request's.
matches() {
  [ -s "$1/token" ] || return 1
  s=$(server_origin "$1") || return 1
  [ "$s" = "$want" ]
}

answer() {
  printf 'username=gs\npassword=%s\n' "$(cat "$1/token")"
  exit 0
}

protocol=
host=
while IFS= read -r line; do
  [ -n "$line" ] || break
  case "$line" in
    protocol=*) protocol=${line#protocol=} ;;
    host=*) host=${line#host=} ;;
  esac
done
[ -n "$protocol" ] && [ -n "$host" ] || exit 0
want=$(origin "$protocol" "$host")

if [ -n "$GS_PROFILE" ]; then
  p="$d"
  if [ "$GS_PROFILE" != default ]; then
    valid "$GS_PROFILE" || exit 0
    p="$d/profiles/$GS_PROFILE"
  fi
  if matches "$p"; then answer "$p"; fi
  exit 0
fi

if matches "$d"; then answer "$d"; fi
found=
for p in "$d"/profiles/*; do
  n=${p##*/}
  valid "$n" || continue
  [ "$n" != default ] || continue
  matches "$p" || continue
  [ -z "$found" ] || exit 0
  found=$p
done
if [ -n "$found" ]; then answer "$found"; fi
exit 0
`

// helperScriptPath is where the helper lives under home.
func helperScriptPath(home string) string {
	return filepath.Join(home, ".config", "gs", "credential-helper.sh")
}

// writeHelperScript installs the current helper under home, replacing the
// file in one rename so a git running at the same moment never reads half
// a script.
func writeHelperScript(home string) error {
	path := helperScriptPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".credential-helper-*.sh")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(helperScript); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o700); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// installHelperScript installs the current helper under home at login. It
// writes when no helper is installed or the installed one is of the same or
// an older format, and leaves a helper of a higher format alone, so this gs
// never undoes the helper a newer gs wrote.
func installHelperScript(home string) error {
	body, err := os.ReadFile(helperScriptPath(home))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil && installedHelperFormat(body) > helperFormat {
		return nil
	}
	return writeHelperScript(home)
}

// installedHelperFormat reads the format line of an installed helper; a
// helper written before formats were recorded is format 1.
func installedHelperFormat(body []byte) int {
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), helperFormatPrefix); ok {
			if n, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil {
				return n
			}
		}
	}
	return 1
}

// UpgradeHelperScript rewrites the credential helper installed under home
// when it is of an older format than this gs writes, so a machine that
// signed in with an older gs gets the current helper without signing in
// again. It never creates the helper (no login, no helper) and never
// replaces one of the same or a newer format. It reports whether it
// rewrote the file. Cheap enough for every gs run: one small read.
func UpgradeHelperScript(home string) (bool, error) {
	body, err := os.ReadFile(helperScriptPath(home))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if installedHelperFormat(body) >= helperFormat {
		return false, nil
	}
	if err := writeHelperScript(home); err != nil {
		return false, err
	}
	return true, nil
}
