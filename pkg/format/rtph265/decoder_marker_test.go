package rtph265_test

import (
	"errors"
	"testing"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
)

// Some cameras set the marker bit on the last packet of every slice (and on every
// parameter set packet), not only on the last packet of the picture. A picture must
// still come out as one access unit.
func TestDecodeMarkerOnEverySlice(t *testing.T) {
	seq := uint16(100)

	single := func(ts uint32, nalu []byte) *rtp.Packet {
		seq++
		return &rtp.Packet{
			Header:  rtp.Header{Version: 2, PayloadType: 98, SequenceNumber: seq, Timestamp: ts, Marker: true},
			Payload: nalu,
		}
	}

	// slice NALU: 2 byte NALU header, then a byte whose top bit is first_slice_segment_in_pic_flag.
	slice := func(typ h265.NALUType, first bool, fill byte) []byte {
		b := byte(0x10)
		if first {
			b |= 0x80
		}
		return []byte{byte(typ) << 1, 1, b, fill, fill, fill}
	}

	// the NALU is sent as a start fragment and an end fragment, the end one carrying the marker.
	fragmented := func(ts uint32, nalu []byte) []*rtp.Packet {
		typ := (nalu[0] >> 1) & 0b111111
		seq++
		start := &rtp.Packet{
			Header:  rtp.Header{Version: 2, PayloadType: 98, SequenceNumber: seq, Timestamp: ts},
			Payload: append([]byte{byte(h265.NALUType_FragmentationUnit) << 1, 1, 0x80 | typ}, nalu[2:4]...),
		}
		seq++
		end := &rtp.Packet{
			Header:  rtp.Header{Version: 2, PayloadType: 98, SequenceNumber: seq, Timestamp: ts, Marker: true},
			Payload: append([]byte{byte(h265.NALUType_FragmentationUnit) << 1, 1, 0x40 | typ}, nalu[4:]...),
		}
		return []*rtp.Packet{start, end}
	}

	var pkts []*rtp.Packet
	var expected [][][]byte

	// a picture of 4 slices: the first is a single NALU packet, the others are fragmented.
	addPicture := func(ts uint32, typ h265.NALUType, params [][]byte, fill byte, check bool) {
		var au [][]byte
		for _, p := range params {
			pkts = append(pkts, single(ts, p))
			au = append(au, p)
		}
		for i := 0; i < 4; i++ {
			s := slice(typ, i == 0, fill+byte(i))
			if i == 0 {
				pkts = append(pkts, single(ts, s))
			} else {
				pkts = append(pkts, fragmented(ts, s)...)
			}
			au = append(au, s)
		}
		if check {
			expected = append(expected, au)
		}
	}

	vps := []byte{byte(h265.NALUType_VPS_NUT) << 1, 1, 0x0c, 0x01}
	sps := []byte{byte(h265.NALUType_SPS_NUT) << 1, 1, 0x01, 0x02}
	pps := []byte{byte(h265.NALUType_PPS_NUT) << 1, 1, 0x03, 0x04}
	sei := []byte{byte(h265.NALUType_PREFIX_SEI_NUT) << 1, 1, 0x05, 0x06}

	// the first picture is partly emitted while the decoder learns that the camera
	// marks every slice, so it is not checked.
	addPicture(1000, h265.NALUType_TRAIL_R, nil, 0x10, false)
	addPicture(2000, h265.NALUType_TRAIL_R, nil, 0x20, true)
	addPicture(3000, h265.NALUType_IDR_W_RADL, [][]byte{vps, sps, pps, sei}, 0x30, true)
	addPicture(4000, h265.NALUType_TRAIL_R, nil, 0x40, true)
	// the last picture is only emitted when the next one starts
	addPicture(5000, h265.NALUType_TRAIL_R, nil, 0x50, false)

	var d rtph265.Decoder
	require.NoError(t, d.Init())

	var aus [][][]byte
	for _, pkt := range pkts {
		au, err := d.Decode(pkt)
		if errors.Is(err, rtph265.ErrMorePacketsNeeded) {
			continue
		}
		require.NoError(t, err)
		aus = append(aus, au)
	}

	// 1 partial first picture, then 3 whole pictures.
	require.Len(t, aus, 4)
	require.Equal(t, expected, aus[1:])
}
