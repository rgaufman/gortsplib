package gortsplib

import (
	"errors"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/stretchr/testify/require"
)

// A session counts as alive only while RTP arrives. A Hanwha recorder serving 16 channels
// left one of them sending RTCP sender reports and no RTP after a restart (6a788d67411fed23231a,
// 22 Dec 2026): the stream was ready for 14 minutes with 0 bytes, because the timeout check
// took a packet on the RTCP port (or an interleaved RTCP frame, or the reply to a keepalive) as activity.

type rtpOnlyAliveHandler struct {
	stream *ServerStream
	// set when the client has set up over TCP.
	tcpSetup atomic.Bool
}

func (h *rtpOnlyAliveHandler) OnDescribe(*ServerHandlerOnDescribeCtx) (*base.Response, *ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, h.stream, nil
}

func (h *rtpOnlyAliveHandler) OnSetup(ctx *ServerHandlerOnSetupCtx) (*base.Response, *ServerStream, error) {
	if ctx.Transport.Protocol == ProtocolTCP {
		h.tcpSetup.Store(true)
	}
	return &base.Response{StatusCode: base.StatusOK}, h.stream, nil
}

func (h *rtpOnlyAliveHandler) OnPlay(*ServerHandlerOnPlayCtx) (*base.Response, error) {
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func rtpOnlyAliveFreePort(t *testing.T) int {
	for range 50 {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		require.NoError(t, err)
		port := pc.LocalAddr().(*net.UDPAddr).Port
		pc.Close()
		if port%2 != 0 {
			continue
		}
		pc2, err := net.ListenPacket("udp", "127.0.0.1:"+strconv.Itoa(port+1))
		if err != nil {
			continue
		}
		pc2.Close()
		return port
	}
	t.Fatal("no free pair of UDP ports")
	return 0
}

type rtpOnlyAliveResult struct {
	err         error
	rtpPackets  int64
	rtcpPackets int64
	// whether the client set up over TCP at any point.
	switchedToTCP bool
}

// runRTPOnlyAlive plays a stream against a client for window and reports what happened.
// The server writes RTCP sender reports every 100 ms, and RTP only when sendRTP says so.
func runRTPOnlyAlive(t *testing.T, protocol *Protocol, sendRTP func(h *rtpOnlyAliveHandler) bool,
	window time.Duration,
) rtpOnlyAliveResult {
	media := &description.Media{
		Type:    description.MediaTypeVideo,
		Formats: []format.Format{&format.H264{PayloadTyp: 96, PacketizationMode: 1}},
	}

	h := &rtpOnlyAliveHandler{}
	rtspPort := func() int {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	}()
	udpPort := rtpOnlyAliveFreePort(t)

	s := &Server{
		Handler:        h,
		RTSPAddress:    "127.0.0.1:" + strconv.Itoa(rtspPort),
		UDPRTPAddress:  "127.0.0.1:" + strconv.Itoa(udpPort),
		UDPRTCPAddress: "127.0.0.1:" + strconv.Itoa(udpPort+1),
	}
	require.NoError(t, s.Start())
	defer s.Close()

	h.stream = &ServerStream{Server: s, Desc: &description.Session{Medias: []*description.Media{media}}}
	require.NoError(t, h.stream.Initialize())
	defer h.stream.Close()

	stop := make(chan struct{})
	defer close(stop)
	go func() {
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		var seq uint16
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			h.stream.WritePacketRTCP(media, &rtcp.SenderReport{SSRC: 1234, NTPTime: uint64(time.Now().UnixNano()), RTPTime: uint32(seq) * 9000})
			if sendRTP(h) {
				seq++
				h.stream.WritePacketRTP(media, &rtp.Packet{
					Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: seq, Timestamp: uint32(seq) * 9000, SSRC: 1234, Marker: true},
					Payload: []byte{0x41, 0x9a, 1, 2, 3},
				})
			}
		}
	}()

	c := &Client{
		Scheme:                "rtsp",
		Host:                  s.RTSPAddress,
		Protocol:              protocol,
		ReadTimeout:           2 * time.Second,
		InitialUDPReadTimeout: 500 * time.Millisecond,
	}
	require.NoError(t, c.Start())
	defer c.Close()

	u, err := base.ParseURL("rtsp://" + s.RTSPAddress + "/stream")
	require.NoError(t, err)
	desc, _, err := c.Describe(u)
	require.NoError(t, err)
	require.NoError(t, c.SetupAll(desc.BaseURL, desc.Medias))

	var res rtpOnlyAliveResult
	var rtpCount, rtcpCount atomic.Int64
	c.OnPacketRTPAny(func(*description.Media, format.Format, *rtp.Packet) { rtpCount.Add(1) })
	c.OnPacketRTCPAny(func(*description.Media, rtcp.Packet) { rtcpCount.Add(1) })
	_, err = c.Play(nil)
	require.NoError(t, err)

	waited := make(chan error, 1)
	go func() { waited <- c.Wait() }()
	select {
	case res.err = <-waited:
	case <-time.After(window):
	}
	res.rtpPackets = rtpCount.Load()
	res.rtcpPackets = rtcpCount.Load()
	res.switchedToTCP = h.tcpSetup.Load()
	return res
}

func rtpOnlyAliveProtocol(p Protocol) *Protocol { return &p }

func TestClientRTCPWithoutRTPTimesOut(t *testing.T) {
	for _, tc := range []struct {
		name     string
		protocol Protocol
		want     error
	}{
		{"UDP", ProtocolUDP, liberrors.ErrClientUDPTimeout{}},
		{"TCP", ProtocolTCP, liberrors.ErrClientTCPTimeout{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := runRTPOnlyAlive(t, rtpOnlyAliveProtocol(tc.protocol),
				func(*rtpOnlyAliveHandler) bool { return false }, 12*time.Second)
			t.Logf("rtp=%d rtcp=%d err=%v", res.rtpPackets, res.rtcpPackets, res.err)
			require.Zero(t, res.rtpPackets)
			require.NotZero(t, res.rtcpPackets, "the server must be sending RTCP, or this proves nothing")
			require.Truef(t, errors.Is(res.err, tc.want), "RTCP alone must end the session with %T, got %v", tc.want, res.err)
		})
	}
}

// The control: the same server, with RTP as well, stays up for more than twice the read timeout.
func TestClientRTPKeepsSessionAlive(t *testing.T) {
	for _, tc := range []struct {
		name     string
		protocol Protocol
	}{
		{"UDP", ProtocolUDP},
		{"TCP", ProtocolTCP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := runRTPOnlyAlive(t, rtpOnlyAliveProtocol(tc.protocol),
				func(*rtpOnlyAliveHandler) bool { return true }, 5*time.Second)
			t.Logf("rtp=%d rtcp=%d err=%v", res.rtpPackets, res.rtcpPackets, res.err)
			require.NoError(t, res.err)
			require.Greater(t, res.rtpPackets, int64(20))
		})
	}
}

// With the transport on automatic, a UDP session that receives RTCP and no RTP must still
// fall back to TCP at the initial check, as one that receives nothing does.
func TestClientAutomaticTransportFallsBackWhenOnlyRTCPArrives(t *testing.T) {
	res := runRTPOnlyAlive(t, nil,
		// RTP only once the client has come back over TCP.
		func(h *rtpOnlyAliveHandler) bool { return h.tcpSetup.Load() }, 5*time.Second)
	t.Logf("rtp=%d rtcp=%d switchedToTCP=%v err=%v", res.rtpPackets, res.rtcpPackets, res.switchedToTCP, res.err)
	require.True(t, res.switchedToTCP, "the client never fell back to TCP")
	require.NoError(t, res.err)
	require.Greater(t, res.rtpPackets, int64(10))
}
