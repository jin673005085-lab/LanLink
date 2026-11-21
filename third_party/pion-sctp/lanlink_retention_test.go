package sctp

import (
	"slices"
	"testing"
)

func TestLanLinkReassemblyReleasesReadData(t *testing.T) {
	for _, mode := range []string{"ordered", "unordered", "ordered MID", "unordered MID"} {
		t.Run(mode, func(t *testing.T) {
			payload := &chunkPayloadData{beginningFragment: true, endingFragment: true, userData: []byte{42}}
			q := &reassemblyQueue{}
			set := []*chunkSet{{chunks: []*chunkPayloadData{payload}}}
			mid := []*chunkSetMID{{chunks: []*chunkPayloadData{payload}}}
			switch mode {
			case "ordered":
				q.ordered = set
			case "unordered":
				q.unordered = set
			case "ordered MID":
				q.useInterleaving, q.orderedMID = true, mid
			case "unordered MID":
				q.useInterleaving, q.unorderedMID = true, mid
			}
			var buf [1]byte
			if n, _, err := q.read(buf[:]); n != 1 || buf[0] != 42 || err != nil {
				t.Fatalf("read = %d, %v, %v", n, buf, err)
			}
			if q.useInterleaving && mid[0] != nil || !q.useInterleaving && set[0] != nil {
				t.Fatal("read retained the consumed chunk set")
			}
		})
	}
	q := &reassemblyQueue{}
	for i := uint32(1); i <= 3; i++ {
		q.unorderedChunks = append(q.unorderedChunks, &chunkPayloadData{tsn: i})
	}
	tail := q.unorderedChunks
	tail[1].beginningFragment, tail[1].endingFragment = true, true
	if set := q.findCompleteUnorderedChunkSet(); set == nil || set.chunks[0].tsn != 2 || tail[2] != nil {
		t.Fatal("unordered extraction retained a stale tail or removed the wrong chunk")
	}
	q.forwardTSNForUnordered(1)
	if tail[0] != nil || !slices.Equal(q.unorderedChunks, tail[1:2]) || q.unorderedChunks[0].tsn != 3 {
		t.Fatal("unordered forward TSN retained skipped chunks or removed live data")
	}
}
