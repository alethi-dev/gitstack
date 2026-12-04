package redact

import (
	"net/url"
	"sort"
	"strings"
)

// secretNameParts mark a variable whose value is a secret.
var secretNameParts = []string{"KEY", "SECRET", "TOKEN", "PASSWORD", "PASSWD", "DSN", "DATABASE_URL", "CREDENTIAL"}

// flagValues are switch values. A variable set to one is a setting, not
// a secret, whatever its name: BUILDKITE_SSH_KEYSCAN=true is no key, and
// hiding it would turn every "true" in a message into <BUILDKITE_SSH_KEYSCAN>.
var flagValues = map[string]bool{"true": true, "false": true, "yes": true, "no": true, "on": true, "off": true}

// SecretVar reports whether the variable name=value holds a secret: its
// name says so (KEY, SECRET, TOKEN, PASSWORD, DSN, DATABASE_URL...), or
// its value is a URL with a user or password in it. Plain settings
// (GITSTACK_STORAGE=shadow, an environment's name, a port) are not, and
// neither is a switch (true, off...) under any name.
func SecretVar(name, value string) bool {
	if flagValues[strings.ToLower(strings.TrimSpace(value))] {
		return false
	}
	n := strings.ToUpper(name)
	for _, p := range secretNameParts {
		if strings.Contains(n, p) {
			return true
		}
	}
	if u, err := url.Parse(strings.TrimSpace(value)); err == nil && u.User != nil && u.Host != "" {
		return true
	}
	return false
}

// minSecretLen is the shortest secret value Values hides: a shorter one
// would match ordinary words in the message.
const minSecretLen = 3

// Values replaces, in s, the value of every secret variable in vars
// (SecretVar), as set and trimmed, with <NAME>. Longer values go first,
// so a secret inside another is not half replaced. It is for messages
// that may quote a setting, such as a config parse error.
func Values(s string, vars map[string]string) string {
	type kv struct{ name, value string }
	var secrets []kv
	for name, v := range vars {
		if !SecretVar(name, v) {
			continue
		}
		for _, form := range []string{v, strings.TrimSpace(v)} {
			if len(form) >= minSecretLen {
				secrets = append(secrets, kv{name, form})
			}
		}
	}
	sort.Slice(secrets, func(i, j int) bool {
		if len(secrets[i].value) != len(secrets[j].value) {
			return len(secrets[i].value) > len(secrets[j].value)
		}
		return secrets[i].name < secrets[j].name
	})
	pairs := make([]string, 0, 2*len(secrets))
	for _, p := range secrets {
		pairs = append(pairs, p.value, "<"+p.name+">")
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// Environ is os.Environ's "NAME=VALUE" list as a map, for Values.
func Environ(environ []string) map[string]string {
	m := make(map[string]string, len(environ))
	for _, e := range environ {
		if k, v, ok := strings.Cut(e, "="); ok {
			m[k] = v
		}
	}
	return m
}
