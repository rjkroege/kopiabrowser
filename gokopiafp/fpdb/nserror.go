package fpdb

import (
	"bytes"
	"encoding/hex"
	"os/exec"
	"regexp"
)

var (
	nsCodeRE   = regexp.MustCompile(`"NSCode" => (-?\d+)`)
	nsDomainRE = regexp.MustCompile(`(?m)^\s*\d+ => "([A-Za-z]+ErrorDomain)"$`)
)

// errorFrom picks "<domain> <code>" out of a throttle row's archived
// NSError (hex of an NSKeyedArchiver bplist), using plutil -p. "" if it
// can't.
func errorFrom(hexBlob string) string {
	if hexBlob == "" {
		return ""
	}

	raw, err := hex.DecodeString(hexBlob)
	if err != nil {
		return ""
	}

	cmd := exec.Command("/usr/bin/plutil", "-p", "-")
	cmd.Stdin = bytes.NewReader(raw)

	out, err := cmd.Output()
	if err != nil {
		return ""
	}

	var domain, code string
	if m := nsDomainRE.FindSubmatch(out); m != nil {
		domain = string(m[1])
	}

	if m := nsCodeRE.FindSubmatch(out); m != nil {
		code = string(m[1])
	}

	switch {
	case domain != "" && code != "":
		return domain + " " + code
	default:
		return domain + code
	}
}
