package main

import (
	"flag"
	"fmt"
	"slices"
	"strings"
)

// The generated lookup contains only CLI vocabulary. All user input stays in
// shell variables, including flag values that contain spaces or metacharacters.
func (catalog commandCatalog) standaloneCompletion(cli *flag.FlagSet, shell string) string {
	entries := make(map[string][]string)
	add := func(key string, words []string) {
		if len(words) != 0 {
			list := strings.Join(words, " ")
			entries[list] = append(entries[list], key)
		}
	}
	visited := make(map[string]bool)
	var visit func(string)
	visit = func(path string) {
		if visited[path] {
			return
		}
		visited[path] = true
		args := catalog.completionArguments(path)
		if path == "config get" || path == "config set" || path == "config unset" {
			slices.Sort(args)
			args = slices.Compact(args)
		}
		add("args:"+path, args)
		words := append(strings.Fields(path), "-")
		flags := catalog.completionWords(cli, words)
		if !slices.Equal(flags, []string{"--help"}) {
			add("flags:"+path, flags)
		}
		for _, arg := range args {
			child := strings.TrimSpace(path + " " + arg)
			if strings.HasPrefix(child, "config get ") || strings.HasPrefix(child, "config unset ") {
				continue
			}
			if strings.HasPrefix(child, "config set ") {
				add("args:"+child, catalog.completionArguments(child))
				continue
			}
			visit(child)
		}
	}
	visit("")
	// With a positional prompt the root still accepts its run flags.
	add("flags:prompt", catalog.completionWords(cli, []string{"some prompt", "-"}))
	var valueFlags []string
	for key, values := range completionValues {
		valueFlags = append(valueFlags, key)
		add("values:"+key, strings.Fields(values))
	}
	slices.Sort(valueFlags)
	add("value-flags", valueFlags)

	var lists []string
	for list := range entries {
		lists = append(lists, list)
	}
	slices.Sort(lists)
	var out strings.Builder
	fish := shell == "fish"
	if fish {
		out.WriteString("function _gx_table\n    switch \"$argv[1]\"\n")
	} else {
		out.WriteString("_gx_table() {\n    case \"$1\" in\n")
	}
	for _, list := range lists {
		words := strings.Fields(list)
		for i, word := range words {
			// Setting names include the literal JSON Schema key "$schema".
			words[i] = "'" + word + "'"
		}
		literals := strings.Join(words, " ")
		keys := entries[list]
		slices.Sort(keys)
		// Keys and values are generated from gx's fixed command vocabulary.
		if fish {
			fmt.Fprintf(&out, "    case '%s'\n        printf '%%s\\n' %s\n", strings.Join(keys, "' '"), literals)
		} else {
			fmt.Fprintf(&out, "    '%s') printf '%%s\\n' %s ;;\n", strings.Join(keys, "'|'"), literals)
		}
	}
	if fish {
		out.WriteString("    end\nend\n" + fishCompletionWords)
	} else {
		out.WriteString("    esac\n}\n" + shCompletionWords)
	}
	return out.String()
}

const shCompletionWords = `_gx_words() {
    local node='' pending='' positional=0 word key candidate known lookup prefix='' cur
    while [ "$#" -gt 1 ]; do
        word="$1"; shift
        if [ -n "$pending" ]; then pending=''; continue; fi
        case "$word" in
            --) return 0 ;;
            -*=*) continue ;;
            -*) key=${word#-}; key=${key#-}
                for known in $(_gx_table value-flags); do
                    if [ "$key" = "$known" ]; then pending=$key; break; fi
                done
                continue ;;
        esac
        if [ "$positional" = 0 ]; then
            for known in $(_gx_table "args:$node"); do
                if [ "$word" = "$known" ]; then node=${node:+$node }$word; continue 2; fi
            done
            positional=1
        fi
    done
    cur=${1-}
    if [ -n "$pending" ]; then
        lookup="values:$pending"
    else
        case "$cur" in
            -*=*) prefix=${cur%%=*}=; key=${prefix%=}; key=${key#-}; lookup="values:${key#-}" ;;
            -*) case "$node" in
                    "config set "*) node="config set" ;;
                    "config unset "*) node="config unset" ;;
                    "config get "*) node="config get" ;;
                    '') if [ "$positional" = 1 ]; then node=prompt; fi ;;
                esac
                lookup="flags:$node" ;;
            *) [ "$positional" = 0 ] || return 0; lookup="args:$node" ;;
        esac
    fi
    known=$(_gx_table "$lookup")
    case "$lookup" in flags:*) known=${known:---help} ;; esac
    while IFS= read -r candidate; do
        [ -n "$candidate" ] || continue
        case "$prefix$candidate" in "$cur"*) printf '%s\n' "$prefix$candidate" ;; esac
    done <<GX_CANDIDATES
$known
GX_CANDIDATES
}
`

const fishCompletionWords = `function _gx_words
    set -l node ''
    set -l pending ''
    set -l positional 0
    set -l cur "$argv[-1]"
    set -e argv[-1]
    for word in $argv
        if test -n "$pending"
            set pending ''
            continue
        end
        switch "$word"
        case --
            return
        case '-*=*'
            continue
        case '-*'
            set -l key (string replace -r '^--?' '' -- "$word")
            if contains -- "$key" (_gx_table value-flags)
                set pending "$key"
            end
            continue
        end
        if test $positional = 0
            if contains -- "$word" (_gx_table "args:$node")
                set node (string trim -- "$node $word")
            else
                set positional 1
            end
        end
    end
    set -l prefix ''
    set -l lookup
    if test -n "$pending"
        set lookup "values:$pending"
    else
        switch "$cur"
        case '-*=*'
            set -l key (string split -m1 = -- "$cur")[1]
            set prefix "$key="
            set lookup values:(string replace -r '^--?' '' -- "$key")
        case '-*'
            switch "$node"
            case 'config set *'
                set node 'config set'
            case 'config unset *'
                set node 'config unset'
            case 'config get *'
                set node 'config get'
            case ''
                if test $positional = 1
                    set node prompt
                end
            end
            set lookup "flags:$node"
        case '*'
            test $positional = 0; or return
            set lookup "args:$node"
        end
    end
    set -l candidates (_gx_table "$lookup")
    if string match -q 'flags:*' -- "$lookup"; and test (count $candidates) = 0
        set candidates --help
    end
    for candidate in $candidates
        set -l result "$prefix$candidate"
        if test -z "$cur"; or test (string sub -l (string length -- "$cur") -- "$result") = "$cur"
            printf '%s\n' "$result"
        end
    end
end
`
