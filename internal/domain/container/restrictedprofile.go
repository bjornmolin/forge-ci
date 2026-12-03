// SPDX-FileCopyrightText: 2026 Digg - Agency for Digital Government
// SPDX-License-Identifier: EUPL-1.2 OR GPL-3.0-or-later

package container

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The rules a Containerfile's final stage is read for, for an image that runs
// on an OpenShift restricted job profile.
const (
	// ProfileRootUser: the final stage sets USER root or 0.
	ProfileRootUser = "C1"
	// ProfileNamedUser: the final stage's USER is a name, not a number.
	ProfileNamedUser = "C2"
	// ProfileWorldWritable: chmod, or COPY/ADD --chmod, grants world write.
	ProfileWorldWritable = "C3"
	// ProfileForeignGroup: chown to a group other than 0 without the
	// chgrp 0 and chmod g=u that let the pool's UID, in group 0, write.
	ProfileForeignGroup = "C4"
	// ProfileNoUser: no stage of the final stage's chain sets a USER, so
	// the image runs as the base image's user.
	ProfileNoUser = "C5"
)

// ProfileFinding is one place a Containerfile's final stage builds an image
// a restricted job profile runs badly. Token is the matched word or words,
// never the instruction.
type ProfileFinding struct {
	Line  int // line the instruction starts on, from 1
	Rule  string
	Token string
}

// numericID is a UID or GID.
var numericID = regexp.MustCompile(`^[0-9]+$`)

// ContainerfileProfile reads the final stage of a Containerfile, the
// instructions after its last FROM, for the restricted-profile rules. A
// final stage without USER whose FROM names an earlier stage has that
// stage's USER, and so on up the chain. A USER whose user is a build
// argument ($UID) is not judged. chmod and chown are read as the first word
// of each simple command of a RUN instruction, after sudo; a command behind
// a variable, a script the RUN calls, or an earlier stage whose files the
// final stage copies is not seen. A file without FROM has no final stage and
// no findings.
func ContainerfileProfile(body string) []ProfileFinding {
	all := instructions(body)

	start := lastFrom(all)
	if start < 0 {
		return nil
	}

	final := all[start:]

	var stage stageScan

	for _, ins := range final {
		switch ins.keyword {
		case instructionCopy, instructionAdd:
			stage.options(ins)
		case instructionRun:
			stage.run(ins)
		}
	}

	stage.found = append(stage.found, userFindings(all, start)...)
	if !stage.groupWritable || !stage.groupZero {
		stage.found = append(stage.found, stage.foreign...)
	}

	return stage.found
}

// lastFrom returns the index of the last FROM, or -1.
func lastFrom(all []instruction) int {
	for index, ins := range slices.Backward(all) {
		if ins.keyword == instructionFrom {
			return index
		}
	}

	return -1
}

// userFindings judges the USER the stage at start runs as, or its absence.
func userFindings(all []instruction, start int) []ProfileFinding {
	user := stageUser(all, start)
	if user == nil {
		return []ProfileFinding{{Line: all[start].line, Rule: ProfileNoUser, Token: "no USER"}}
	}

	if len(user.words) == 0 || strings.Contains(user.words[0], "$") {
		return nil
	}

	name, _, _ := strings.Cut(user.words[0], ":")

	switch {
	case name == "root" || name == "0":
		return []ProfileFinding{{Line: user.line, Rule: ProfileRootUser, Token: "USER " + name}}
	case !numericID.MatchString(name):
		return []ProfileFinding{{Line: user.line, Rule: ProfileNamedUser, Token: "USER " + name}}
	default:
		return nil
	}
}

// stageUser returns the last USER of the stage whose FROM is all[start], or,
// when it has none and its FROM names an earlier stage by name or index, that
// stage's: a stage built on another runs as its user. nil when no stage of
// the chain sets one.
func stageUser(all []instruction, start int) *instruction {
	for start >= 0 {
		end := len(all)

		var user *instruction

		for index := start + 1; index < end; index++ {
			switch all[index].keyword {
			case instructionFrom:
				end = index
			case "USER":
				user = &all[index]
			}
		}

		if user != nil {
			return user
		}

		start = parentStage(all, start)
	}

	return nil
}

// parentStage returns the index of the earlier stage the FROM at all[start]
// builds on, by its AS name or its index, or -1 when it names an image.
func parentStage(all []instruction, start int) int {
	words := withoutOptions(all[start].words)
	if len(words) == 0 {
		return -1
	}

	base, stage := strings.ToLower(words[0]), 0

	for index := range start {
		if all[index].keyword != instructionFrom {
			continue
		}

		named := withoutOptions(all[index].words)
		if base == strconv.Itoa(stage) || (len(named) == 3 && strings.EqualFold(named[1], "AS") && strings.ToLower(named[2]) == base) {
			return index
		}

		stage++
	}

	return -1
}

// stageScan collects the chmod and chown findings of a final stage. foreign
// holds the C4 candidates, reported unless the stage both runs chgrp 0 (or
// chown to group 0) and chmod g=u (or g+w).
type stageScan struct {
	found, foreign           []ProfileFinding
	groupWritable, groupZero bool
}

// options reads the --chmod and --chown of a COPY or ADD.
func (stage *stageScan) options(ins instruction) {
	for _, word := range ins.words {
		if !strings.HasPrefix(word, "--") {
			return
		}

		if mode, ok := strings.CutPrefix(word, "--chmod="); ok && worldWritable(mode) {
			stage.found = append(stage.found, ProfileFinding{Line: ins.line, Rule: ProfileWorldWritable, Token: "--chmod=" + mode})
		}

		if owner, ok := strings.CutPrefix(word, "--chown="); ok {
			if group := ownerGroup(owner); group != "" && !isGroupZero(group) {
				stage.foreign = append(stage.foreign, ProfileFinding{Line: ins.line, Rule: ProfileForeignGroup, Token: "--chown to group " + group})
			}
		}
	}
}

// run reads the chmod, chgrp and chown commands of a RUN.
func (stage *stageScan) run(ins instruction) {
	for command := range strings.SplitSeq(commandSeparator.ReplaceAllString(ins.runScript(), "\n"), "\n") {
		name, operand := commandOperand(strings.Fields(command))

		switch name {
		case "chmod":
			if worldWritable(operand) {
				stage.found = append(stage.found, ProfileFinding{Line: ins.line, Rule: ProfileWorldWritable, Token: "chmod " + operand})
			}

			stage.groupWritable = stage.groupWritable || strings.Contains(operand, "g=u") || strings.Contains(operand, "g+w")
		case "chgrp":
			stage.groupZero = stage.groupZero || isGroupZero(operand)
		case "chown":
			group := ownerGroup(operand)

			switch {
			case isGroupZero(group):
				stage.groupZero = true
			case group != "":
				stage.foreign = append(stage.foreign, ProfileFinding{Line: ins.line, Rule: ProfileForeignGroup, Token: "chown to group " + group})
			}
		}
	}
}

// commandOperand returns the tool of a simple command, by its file name,
// and its first argument that is not an option. Leading assignments, and
// sudo with its options, stand before the tool.
func commandOperand(words []string) (string, string) {
	for len(words) > 0 && strings.Contains(words[0], "=") {
		words = words[1:]
	}

	if len(words) > 0 && words[0] == "sudo" {
		words = words[1:]
		for len(words) > 0 && strings.HasPrefix(words[0], "-") {
			words = words[1:]
		}
	}

	if len(words) == 0 {
		return "", ""
	}

	for _, word := range words[1:] {
		if !strings.HasPrefix(word, "-") {
			return path.Base(words[0]), strings.Trim(word, `"'`)
		}
	}

	return path.Base(words[0]), ""
}

// ownerGroup returns the group of a chown owner spec, user:group or
// user.group, or "" when it names none.
func ownerGroup(owner string) string {
	if _, group, ok := strings.Cut(owner, ":"); ok {
		return group
	}

	if _, group, ok := strings.Cut(owner, "."); ok {
		return group
	}

	return ""
}

func isGroupZero(group string) bool { return group == "0" || group == "root" }

// worldWritable reports whether a chmod mode grants others write without
// the sticky bit: 777, 0666 or 00777, o+w or a+w, but not 1777, 01777 or
// a+wt.
func worldWritable(mode string) bool {
	if numericID.MatchString(mode) {
		bits, err := strconv.ParseUint(mode, 8, 32)

		return err == nil && bits&0o2 != 0 && bits&0o1000 == 0
	}

	for clause := range strings.SplitSeq(mode, ",") {
		at := strings.IndexAny(clause, "+=")
		if at < 0 {
			continue
		}

		who, perms := clause[:at], clause[at+1:]
		if strings.ContainsAny(who, "oa") && strings.Contains(perms, "w") && !strings.Contains(perms, "t") {
			return true
		}
	}

	return false
}
