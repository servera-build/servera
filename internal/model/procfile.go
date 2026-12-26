package model

import "strings"

// ProcfileLine is a process of a Procfile and its command.
type ProcfileLine struct{ Name, Command string }

// ReadProcfile gives the lines of a Procfile in their order. The planner of a folder and the build of a
// repository both read it here, so that an app runs the same either way.
func ReadProcfile(text string) (out []ProcfileLine) {
	for _, line := range strings.Split(text, "\n") {
		name, command, ok := strings.Cut(line, ":")
		name, command = strings.TrimSpace(name), strings.TrimSpace(command)
		if ok && name != "" && command != "" && !strings.HasPrefix(name, "#") {
			out = append(out, ProcfileLine{name, command})
		}
	}
	return out
}
