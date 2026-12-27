// Copyright 2022 The OPA Authors.  All rights reserved.
// Use of this source code is governed by an Apache2
// license that can be found in the LICENSE file.

package disk

import (
	"testing"

	"github.com/open-policy-agent/opa/v1/storage"
)

func TestDataPathKeyRoundTripEscapedSegments(t *testing.T) {
	pm := newPathMapper(1, 1)
	want := storage.Path{"foo bar", "%62", "a/b"}
	key, err := pm.DataPath2Key(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pm.DataKey2Path(key)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(want) {
		t.Fatalf("DataKey2Path(DataPath2Key(%v)) = %v, want %v", want, got, want)
	}
}

func TestIsDisjoint(t *testing.T) {
	t.Parallel()

	paths := func(ps ...string) pathSet {
		ret := make([]storage.Path, len(ps))
		for i := range ps {
			ret[i] = storage.MustParsePath(ps[i])
		}
		return ret
	}

	for _, tc := range []struct {
		note       string
		ps         pathSet
		overlapped bool
	}{
		{
			note: "simple disjoint",
			ps:   paths("/foo", "/bar", "/baz"),
		},
		{
			note:       "simple overlapping",
			ps:         paths("/foo", "/foo/bar"),
			overlapped: true,
		},
		{
			note:       "three overlapping",
			ps:         paths("/fox", "/foo/bar", "/foo"),
			overlapped: true,
		},
		{
			note:       "wildcard overlapping, last",
			ps:         paths("/foo", "/foo/*"),
			overlapped: true,
		},
		{
			note:       "wildcard overlapping, middle",
			ps:         paths("/foo/bar/baz", "/foo/*/baz"),
			overlapped: true,
		},
	} {
		t.Run(tc.note, func(t *testing.T) {
			t.Parallel()

			act := tc.ps.IsDisjoint()
			if !tc.overlapped != act {
				t.Errorf("path set: %v, disjoint == %v, expected %v", tc.ps, act, !tc.overlapped)
			}
		})
	}
}
