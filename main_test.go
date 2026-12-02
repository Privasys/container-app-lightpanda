// Copyright (c) Privasys. All rights reserved.
// Licensed under the GNU Affero General Public License v3.0. See LICENSE file for details.

package main

import (
	"errors"
	"testing"
)

func TestPageContent(t *testing.T) {
	for _, tc := range []struct {
		name, out, content, err string
	}{
		{"loaded", `{"content":"# Hi\n","error":null}`, "# Hi\n", ""},
		{"wait deadline keeps the page", `{"content":"# Hi\n","error":"Timeout"}`, "# Hi\n", ""},
		{"navigation failure", `{"content":"# Navigation failed","error":"CouldntResolveHost"}`, "", "CouldntResolveHost"},
		{"crash without output", ``, "", errNoResult.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			content, err := pageContent([]byte(tc.out))
			if content != tc.content {
				t.Errorf("content = %q, want %q", content, tc.content)
			}
			if (err == nil) != (tc.err == "") || (err != nil && err.Error() != tc.err) {
				t.Errorf("err = %v, want %q", err, tc.err)
			}
		})
	}
	if _, err := pageContent(nil); !errors.Is(err, errNoResult) {
		t.Errorf("empty output: err = %v, want errNoResult", err)
	}
}
