package gortsplib

import (
	"bufio"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/conn"
	"github.com/bluenviron/gortsplib/v5/pkg/headers"
)

func TestClientTransportSelectionAcrossMedias(t *testing.T) {
	// This captured SDP advertises Opus first, then H264 mode 0 and metadata.
	// Derive the ordering and mode controls from the same camera description.
	data, err := os.ReadFile("testdata/audio_first_h264_mode0_991d041.sdp")
	require.NoError(t, err)

	for _, ca := range []struct {
		name       string
		videoFirst bool
		mode       int
		protocol   *Protocol
		setupAll   bool
		want       Protocol
		wantError  bool
	}{
		{name: "audio first individual setup", want: ProtocolTCP},
		{name: "audio first setup all", setupAll: true, want: ProtocolTCP},
		{name: "video first", videoFirst: true, want: ProtocolTCP},
		{name: "mode 1 remains UDP", mode: 1, want: ProtocolUDP},
		{name: "explicit UDP is respected", protocol: new(ProtocolUDP), want: ProtocolUDP, wantError: true},
	} {
		t.Run(ca.name, func(t *testing.T) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			defer l.Close()
			address := "rtsp://" + l.Addr().String() + "/stream/"
			sdp := strings.ReplaceAll(string(data), "rtsp://192.0.2.1/", "rtsp://"+l.Addr().String()+"/")
			if ca.videoFirst {
				sections := strings.Split(sdp, "m=")
				sections[1], sections[2] = sections[2], sections[1]
				sdp = strings.Join(sections, "m=")
			}
			if ca.mode == 1 {
				sdp = strings.ReplaceAll(sdp, "packetization-mode=0", "packetization-mode=1")
			}
			setups := make(chan headers.TransportProtocol, 4)
			serverDone := make(chan error, 1)
			go func() {
				serverDone <- func() error {
					nconn, err := l.Accept()
					if err != nil {
						return err
					}
					defer nconn.Close()
					if err = nconn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
						return err
					}
					bc := conn.NewConn(bufio.NewReader(nconn), nconn)
					for {
						req, err := bc.ReadRequest()
						if err == io.EOF {
							return nil
						}
						if err != nil {
							return err
						}
						res := &base.Response{StatusCode: base.StatusOK, Header: base.Header{"CSeq": req.Header["CSeq"]}}
						switch req.Method {
						case base.Options:
							res.Header["Public"] = base.HeaderValue{"DESCRIBE, SETUP, PLAY, TEARDOWN"}
						case base.Describe:
							res.Header["Content-Type"] = base.HeaderValue{"application/sdp"}
							res.Header["Content-Base"] = base.HeaderValue{address}
							res.Body = []byte(sdp)
						case base.Setup:
							var tr headers.Transport
							if err := tr.Unmarshal(req.Header["Transport"]); err != nil {
								return err
							}
							setups <- tr.Protocol
							if tr.Protocol == headers.TransportProtocolUDP {
								tr.ServerPorts = &[2]int{50000, 50001}
							}
							res.Header["Transport"] = tr.Marshal()
							res.Header["Session"] = base.HeaderValue{"session"}
						}
						if err := bc.WriteResponse(res); err != nil {
							return err
						}
						if req.Method == base.Teardown {
							return nil
						}
					}
				}()
			}()
			defer func() { require.NoError(t, <-serverDone) }()

			u, err := base.ParseURL(strings.TrimSuffix(address, "/"))
			require.NoError(t, err)
			c := &Client{Scheme: u.Scheme, Host: u.Host, Protocol: ca.protocol}
			require.NoError(t, c.Start())
			defer c.Close()
			desc, _, err := c.Describe(u)
			require.NoError(t, err)
			if ca.setupAll {
				err = c.SetupAll(desc.BaseURL, desc.Medias)
			} else {
				for _, media := range desc.Medias {
					_, err = c.Setup(desc.BaseURL, media, 0, 0)
					if err != nil {
						break
					}
				}
			}
			if ca.wantError {
				require.EqualError(t, err, "H264 packetization-mode=0 is only supported when reading with TCP")
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, ca.want, c.Transport().Session.Protocol)
			count := len(desc.Medias)
			if ca.wantError {
				count = 1
			}
			require.Len(t, setups, count)
			for range count {
				want := headers.TransportProtocolUDP
				if ca.want == ProtocolTCP {
					want = headers.TransportProtocolTCP
				}
				require.Equal(t, want, <-setups)
			}
		})
	}
}
