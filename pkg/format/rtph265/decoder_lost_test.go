package rtph265

import (
	"testing"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"
)

// The image of a picture is lost on the network after its parameter sets arrived
// (VPS, SPS, PPS, then a fragmented IDR with a missing fragment). The parameter sets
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
	trail := []byte{byte(h265.NALUType_TRAIL_R) << 1, 1, 0x80, 1, 2, 3}
	idr := byte(h265.NALUType_IDR_W_RADL)

	var aus [][][]byte
	push := func(au [][]byte, _ uint32) {
		if au != nil {
			aus = append(aus, au)
		}
	}
	push(send(1000, true, trail))
	push(send(2000, false, []byte{byte(h265.NALUType_VPS_NUT) << 1, 1, 1}))
	push(send(2000, false, []byte{byte(h265.NALUType_SPS_NUT) << 1, 1, 2}))
	push(send(2000, false, []byte{byte(h265.NALUType_PPS_NUT) << 1, 1, 3}))
	push(send(2000, false, []byte{byte(h265.NALUType_FragmentationUnit) << 1, 1, 0x80 | idr, 0x80, 1}))
	seq++ // the middle fragment is lost
	push(send(2000, true, []byte{byte(h265.NALUType_FragmentationUnit) << 1, 1, 0x40 | idr, 9}))
	push(send(3000, true, trail))
	push(send(4000, true, trail))

	for i, au := range aus {
		slices := 0
		for _, nalu := range au {
			if h265.NALUType((nalu[0]>>1)&0b111111) < h265.NALUType_VPS_NUT {
				slices++
			}
		}
		require.NotZero(t, slices, "access unit %d has no slice: %v", i, au)
	}
}
