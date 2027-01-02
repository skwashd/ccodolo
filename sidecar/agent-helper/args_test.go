package main

import (
	"reflect"
	"testing"
	"time"
)

func TestParseHold(t *testing.T) {
	good := []struct {
		name string
		in   []string
		want holdArgs
	}{
		{"one address", []string{"a:1", "--", "cmd"}, holdArgs{[]string{"a:1"}, []string{"cmd"}, defaultWait}},
		{"two addresses", []string{"a:1", "b:2", "--", "cmd", "x"}, holdArgs{[]string{"a:1", "b:2"}, []string{"cmd", "x"}, defaultWait}},
		{"wait", []string{"--wait", "2s", "a:1", "--", "cmd"}, holdArgs{[]string{"a:1"}, []string{"cmd"}, 2 * time.Second}},
		{"a second -- belongs to the command", []string{"a:1", "--", "cmd", "--", "y"}, holdArgs{[]string{"a:1"}, []string{"cmd", "--", "y"}, defaultWait}},
	}
	for _, tc := range good {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseHold(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
	bad := [][]string{
		nil,
		{"a:1"},
		{"a:1", "--"},
		{"--", "cmd"},
		{"a:1", "cmd"},
		{"--wait", "soon", "a:1", "--", "cmd"},
		{"--wait", "-1s", "a:1", "--", "cmd"},
	}
	for _, in := range bad {
		if _, err := parseHold(in); err == nil {
			t.Errorf("parseHold(%q) should fail", in)
		}
	}
}
