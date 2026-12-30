package main

import "github.com/ifeelsam/sightline/server/internal/h26x"

type h26xParams = h26x.ParamSets

func splitAnnexB(b []byte) [][]byte { return h26x.SplitAnnexB(b) }

func prependParams(codec string, ps h26x.ParamSets, nalus [][]byte, key bool) [][]byte {
	out := nalus[:0]
	for _, n := range nalus {
		if !h26x.IsAUD(codec, n) {
			out = append(out, n)
		}
	}
	if key {
		out = h26x.PrependParams(codec, ps, out)
	}
	return out
}
