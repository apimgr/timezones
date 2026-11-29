package main

import (
	"reflect"
	"testing"
)

func TestInteractiveInventoriesMatchCLIHelpOrder(t *testing.T) {
	root := newRootCommand()
	var helpOrder []string
	for _, command := range root.Commands() {
		if command.Name() == "help" || command.Name() == "completion" {
			continue
		}
		if command.Name() == "token" {
			for _, child := range command.Commands() {
				if child.Name() == "help" || child.Name() == "completion" {
					continue
				}
				helpOrder = append(helpOrder, "token "+child.Name())
			}
			continue
		}
		if command.RunE != nil {
			helpOrder = append(helpOrder, command.Name())
		}
	}

	for name, inventory := range map[string][]interactiveCommand{
		"GUI screens": guiScreenInventory(),
		"TUI views":   tuiViewInventory(),
	} {
		got := make([]string, 0, len(inventory))
		counts := make(map[string]int, len(inventory))
		for _, item := range inventory {
			got = append(got, item.name)
			counts[item.name]++
		}
		if !reflect.DeepEqual(got, helpOrder) {
			t.Errorf("%s order = %v, CLI help order = %v", name, got, helpOrder)
		}
		for _, command := range helpOrder {
			if counts[command] != 1 {
				t.Errorf("%s contains %q %d times, want exactly once", name, command, counts[command])
			}
		}
	}
}
