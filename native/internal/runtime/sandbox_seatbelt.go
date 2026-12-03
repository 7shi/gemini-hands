package runtime

import "strings"

// seatbeltProfile is the macOS Seatbelt policy for run_command.
// denyPaths cannot be read or written. readOnlyPaths (~/.ssh) stay readable
// so SSH Host aliases and private keys work, and writes to them are still
// denied. The model can read SSH private keys.
func seatbeltProfile(workspace string, tempDirs, denyPaths, readOnlyPaths []string) string {
	ws := Canonical(workspace)
	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(allow default)\n")
	b.WriteString("(deny file-write*)\n")
	b.WriteString("(allow file-write*\n")
	b.WriteString(`    (subpath "` + sbplString(ws) + "\")\n")

	seenAllow := map[string]struct{}{ws: {}}
	for _, dir := range tempDirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		clean := Canonical(dir)
		if clean == "" || clean == "/" {
			continue
		}
		if _, ok := seenAllow[clean]; ok {
			continue
		}
		seenAllow[clean] = struct{}{}
		b.WriteString(`    (subpath "` + sbplString(clean) + "\")\n")
	}

	for _, lit := range []string{
		"/dev/null",
		"/dev/zero",
		"/dev/tty",
		"/dev/stdout",
		"/dev/stderr",
		"/dev/dtracehelper",
	} {
		b.WriteString(`    (literal "` + lit + "\")\n")
	}
	b.WriteString("    (subpath \"/dev/fd\"))\n")
	b.WriteString(`(deny file-write-unlink (literal "` + sbplString(ws) + "\"))\n")
	b.WriteString("(deny file-read* file-write* (regex #\"^/dev/r?disk\"))\n")

	// Last matching rule wins, so credential and audit denials stay enforced
	// even if the workspace or TMPDIR contains them.
	appendSeatbeltDeny(&b, "file-read* file-write*", expandSandboxPaths(denyPaths, workspace, false))
	// ~/.ssh write denial comes after the workspace write allow, so the
	// directory stays read-only even when it sits inside the workspace.
	// file-read* is not denied.
	appendSeatbeltDeny(&b, "file-write*", expandSandboxPaths(readOnlyPaths, workspace, true))
	return b.String()
}

func appendSeatbeltDeny(b *strings.Builder, operations string, paths []string) {
	if len(paths) == 0 {
		return
	}
	b.WriteString("(deny " + operations + "\n")
	for i, p := range paths {
		b.WriteString(`    (subpath "` + sbplString(p) + `")`)
		if i == len(paths)-1 {
			b.WriteString(")\n")
		} else {
			b.WriteString("\n")
		}
	}
}

func sbplString(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case 0, '\r', '\n':
			continue
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
