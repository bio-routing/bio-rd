package server

import (
	"bytes"
	"testing"

	bnet "github.com/bio-routing/bio-rd/net"
	"github.com/bio-routing/bio-rd/protocols/bgp/packet"
	"github.com/bio-routing/bio-rd/protocols/bgp/types"
	"github.com/bio-routing/bio-rd/route"
	"github.com/bio-routing/bio-rd/routingtable"
	"github.com/bio-routing/bio-rd/routingtable/adjRIBIn"
	"github.com/bio-routing/bio-rd/routingtable/filter"
	"github.com/bio-routing/bio-rd/routingtable/locRIB"
	"github.com/bio-routing/bio-rd/routingtable/vrf"
	"github.com/stretchr/testify/assert"

	biotesting "github.com/bio-routing/bio-rd/testing"
)

func TestFSMAFIInitDispose(t *testing.T) {
	f := &fsmAddressFamily{
		afi:               packet.AFIIPv4,
		safi:              packet.SAFIUnicast,
		rib:               locRIB.New("inet.0"),
		importFilterChain: filter.NewAcceptAllFilterChain(),
		exportFilterChain: filter.NewAcceptAllFilterChain(),
		fsm: &FSM{
			peer: &peer{
				routerID:        100,
				localASN:        15169,
				adjRIBInFactory: adjRIBInFactory{},
				vrf:             vrf.NewUntrackedVRF("vrf0", 0),
			},
			con: &biotesting.MockConn{
				Buf: bytes.NewBuffer(nil),
			},
		},
		addPathTX: routingtable.ClientOptions{
			BestOnly: true,
		},
	}

	assert.Equal(t, uint64(0), f.rib.ClientCount())

	f.init()
	assert.NotEqual(t, nil, f.adjRIBIn)
	assert.Equal(t, true, f.fsm.peer.vrf.IsContributingASN(15169))
	assert.NotEqual(t, true, f.fsm.peer.vrf.IsContributingASN(15170))

	assert.NotEqual(t, nil, f.adjRIBOut)
	assert.NotEqual(t, nil, f.updateSender)

	assert.Equal(t, uint64(1), f.adjRIBIn.ClientCount())
	assert.Equal(t, uint64(1), f.rib.ClientCount())
	assert.Equal(t, uint64(1), f.adjRIBOut.ClientCount())

	assert.Equal(t, true, f.initialized)

	// Dispose
	f.dispose()

	f.updateSender.wg.Wait()
	assert.Equal(t, false, f.fsm.peer.vrf.IsContributingASN(15169))
	assert.Equal(t, uint64(0), f.rib.ClientCount())
	assert.Equal(t, nil, f.adjRIBOut)
	assert.Equal(t, false, f.initialized)
}

func TestProcessAttributes(t *testing.T) {
	unknown3 := &packet.PathAttribute{
		Transitive: true,
		TypeCode:   100,
		Value:      []byte{1, 2, 3, 4},
		Next:       nil,
	}

	unknown2 := &packet.PathAttribute{
		Transitive: false,
		TypeCode:   150,
		Value:      []byte{20},
		Next:       unknown3,
	}

	unknown1 := &packet.PathAttribute{
		Transitive: true,
		TypeCode:   200,
		Value:      []byte{5, 6},
		Next:       unknown2,
	}

	asPath := &packet.PathAttribute{
		Transitive: true,
		TypeCode:   packet.ASPathAttr,
		Value: &types.ASPath{
			types.ASPathSegment{
				Type: types.ASSequence,
				ASNs: []uint32{},
			},
		},
		Next: unknown1,
	}

	f := &fsmAddressFamily{}

	p := &route.Path{
		BGPPath: &route.BGPPath{},
	}
	f.processAttributes(asPath, p)

	expectedCodes := []uint8{200, 100}
	expectedValues := [][]byte{{5, 6}, {1, 2, 3, 4}}

	i := 0
	for _, attr := range p.BGPPath.UnknownAttributes {
		assert.Equal(t, true, attr.Transitive, "Transitive")
		assert.Equal(t, expectedCodes[i], attr.TypeCode, "Code")
		assert.Equal(t, expectedValues[i], attr.Value, "Value")
		i++
	}

	assert.Equal(t, 2, i, "Count")
}

// RFC 4271 and RFC 4760 allow MP_REACH_NLRI with an empty NLRI list. The
// decoder represents that list as a nil NLRI.
func TestProcessUpdateMPReachNLRI(t *testing.T) {
	nextHop := bnet.IPv6FromBlocks(0x2001, 0xdb8, 0, 0, 0, 0, 0, 1).Ptr()
	pfx := bnet.NewPfx(bnet.IPv6FromBlocks(0x2001, 0xdb8, 0, 1, 0, 0, 0, 0), 64).Ptr()

	tests := []struct {
		name        string
		nlri        *packet.NLRI
		wantRoutes  int
		wantPrefix  string
		wantNextHop string
	}{
		{
			name:       "empty NLRI adds nothing",
			nlri:       nil,
			wantRoutes: 0,
		},
		{
			name: "non-empty NLRI adds the route",
			nlri: &packet.NLRI{
				Prefix: pfx,
			},
			wantRoutes:  1,
			wantPrefix:  pfx.String(),
			wantNextHop: nextHop.String(),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw := mustEncodeMPReachUpdate(t, nextHop, test.nlri)
			msg, err := packet.Decode(bytes.NewBuffer(raw), &packet.DecodeOptions{})
			assert.NoError(t, err)

			update := msg.Body.(*packet.BGPUpdate)
			reach, unreach := getMPReachAndUnreachNLRIs(update)
			assert.NotNil(t, reach)
			assert.Nil(t, unreach)
			if test.nlri == nil {
				assert.Nil(t, reach.NLRI)
				assert.Equal(t, nextHop.String(), reach.NextHop.String())
			}

			f := newUpdateTestAddressFamily(packet.AFIIPv6)
			f.processUpdate(update, false, 1)

			routes := f.adjRIBIn.Dump()
			assert.Equal(t, test.wantRoutes, len(routes))
			assert.Equal(t, int64(test.wantRoutes), f.adjRIBIn.RouteCount())
			if test.wantRoutes == 0 {
				return
			}

			assert.Equal(t, test.wantPrefix, routes[0].Prefix().String())
			assert.Equal(t, test.wantNextHop, routes[0].Paths()[0].BGPPath.BGPPathA.NextHop.String())
		})
	}
}

func mustEncodeMPReachUpdate(t *testing.T, nextHop *bnet.IP, nlri *packet.NLRI) []byte {
	t.Helper()

	update := &packet.BGPUpdate{
		PathAttributes: &packet.PathAttribute{
			TypeCode: packet.OriginAttr,
			Value:    uint8(packet.IGP),
			Next: &packet.PathAttribute{
				TypeCode: packet.ASPathAttr,
				Value: &types.ASPath{
					{
						Type: types.ASSequence,
						ASNs: []uint32{65001},
					},
				},
				Next: &packet.PathAttribute{
					TypeCode: packet.MultiProtocolReachNLRIAttr,
					Value: packet.MultiProtocolReachNLRI{
						AFI:     packet.AFIIPv6,
						SAFI:    packet.SAFIUnicast,
						NextHop: nextHop,
						NLRI:    nlri,
					},
				},
			},
		},
	}

	raw, err := update.SerializeUpdate(&packet.EncodeOptions{})
	assert.NoError(t, err)
	return raw
}

func newUpdateTestAddressFamily(afi uint16) *fsmAddressFamily {
	ribVRF := vrf.NewUntrackedVRF("vrf0", 0)
	peerAddr := bnet.IPv6FromBlocks(0x2001, 0xdb8, 0, 0, 0, 0, 0, 2).Ptr()

	return &fsmAddressFamily{
		afi:  afi,
		safi: packet.SAFIUnicast,
		fsm: &FSM{
			peer: &peer{
				addr:     peerAddr,
				localASN: 65000,
				peerASN:  65001,
				vrf:      ribVRF,
			},
		},
		adjRIBIn: adjRIBIn.New(filter.NewAcceptAllFilterChain(), ribVRF, routingtable.SessionAttrs{
			RouterID: 1,
			PeerIP:   peerAddr,
			LocalASN: 65000,
			PeerASN:  65001,
			Type:     route.BGPPathType,
		}),
	}
}
