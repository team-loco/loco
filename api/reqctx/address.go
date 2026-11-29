package reqctx

import (
	"net/netip"
	"strings"

	"connectrpc.com/connect/v2"
)

const forwardedForHeader = "X-Forwarded-For"

// ClientAddress is where a request came from, recorded for display and audit only; never base an
// access decision on it. Each of trustedProxyHops proxies in front of the API appends the address
// it received the request from to X-Forwarded-For, so the entry that many places from the right is
// the first one a client cannot choose. Without trusted proxies, or when the header is shorter or
// unparsable, the peer address is used.
func ClientAddress(info *connect.CallInfo, trustedProxyHops int) netip.Addr {
	if trustedProxyHops > 0 {
		var entries []string
		for _, line := range info.RequestHeader().Values(forwardedForHeader) {
			for entry := range strings.SplitSeq(line, ",") {
				entries = append(entries, strings.TrimSpace(entry))
			}
		}
		if len(entries) >= trustedProxyHops {
			if addr, err := netip.ParseAddr(entries[len(entries)-trustedProxyHops]); err == nil {
				return addr
			}
		}
	}
	peer, err := netip.ParseAddrPort(info.PeerAddr)
	if err != nil {
		return netip.Addr{}
	}
	return peer.Addr()
}
