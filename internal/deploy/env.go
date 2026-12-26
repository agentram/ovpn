package deploy

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// CheckEnvValue refuses a value that the shell of the server would run as a command or could not read.
// A deploy reads .env with the shell and passes the image of Xray to eval. Quotes, $name and characters
// such as # or ! stay allowed: they worked before, for example in a password.
func CheckEnvValue(name, value string) error {
	refused := fmt.Errorf("the value of %s has characters that the shell of a server would take for a command", name)
	if name == "XRAY_IMAGE" {
		if strings.ContainsFunc(value, func(r rune) bool {
			return r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("._-/:@", r)
		}) {
			return refused
		}
		return nil
	}
	value = strings.TrimRight(value, " \t\r")
	quote, escaped := rune(0), false
	for i, r := range value {
		switch {
		case unicode.IsControl(r):
			return refused
		case escaped:
			escaped = false
		case quote == '\'':
			if r == '\'' {
				quote = 0
			}
		case r == '\\':
			escaped = true
		case r == '`' || strings.HasPrefix(value[i:], "$("):
			return refused
		case quote == '"':
			if r == '"' {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case r == '>':
			// The shell writes to a file with the rest as its name. Without a path this file is
			// in the folder of the deploy, and the value works.
			if rest := value[i+1:]; rest == "" || strings.ContainsAny(rest, "./&>|$~*?[") {
				return refused
			}
		case unicode.IsSpace(r) || strings.ContainsRune(";&|<()", r):
			return refused
		}
	}
	if quote != 0 || escaped {
		return errors.New("the value of " + name + " has a quote or a backslash that is not closed")
	}
	return nil
}
