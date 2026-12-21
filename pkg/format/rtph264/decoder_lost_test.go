package rtph264

import (
	"testing"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"
)

// The image of a picture is lost on the network after its parameter sets arrived
// (SPS, PPS, then a fragmented IDR with a missing fragment). The parameter sets
// must not be emitted as an access unit of their own: the DTS extractor rejects an
// access unit without a slice, and the recorder restarts its file.
func TestDecodeLostIDRAfterParameterSets(t *testing.T) {
	d := &Decoder{}
	require.NoError(t, d.Init())

	seq := uint16(100)
	send := func(ts uint32, marker bool, payload []byte) ([][]byte, uint32) {
		au, auTS, err := d.Decode2(&rtp.Packet{
			Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: seq, Timestamp: ts, Marker: marker},
			Payload: payload,
		})
		seq++
		if err != nil {
			t.Logf("seq %d ts %d: %v", seq-1, ts, err)
			return nil, 0
		}
		t.Logf("seq %d ts %d: access unit of %d NALU(s) at ts %d", seq-1, ts, len(au), auTS)
		return au, auTS
	}
	trail := []byte{0x41, 0x9a, 1, 2, 3}

	var aus [][][]byte
	push := func(au [][]byte, _ uint32) {
		if au != nil {
			aus = append(aus, au)
		}
	}
	push(send(1000, true, trail))
	push(send(2000, false, []byte{0x67, 1, 2}))
	push(send(2000, false, []byte{0x68, 1, 3}))
	push(send(2000, false, []byte{0x7c, 0x85, 0x88, 1}))
	seq++ // the middle fragment is lost
	push(send(2000, true, []byte{0x7c, 0x45, 9}))
	push(send(3000, true, trail))
	push(send(4000, true, trail))

	for i, au := range aus {
		slices := 0
		for _, nalu := range au {
			if typ := h264.NALUType(nalu[0] & 0x1F); typ >= h264.NALUTypeNonIDR && typ <= h264.NALUTypeIDR {
				slices++
			}
		}
		require.NotZero(t, slices, "access unit %d has no slice: %v", i, au)
	}
}
