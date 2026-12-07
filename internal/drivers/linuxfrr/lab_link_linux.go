package linuxfrr

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"github.com/xmahdi1/netstate/internal/intent"
)

var ErrLabIsolation = errors.New("write requires a private Linux namespace with one local veth pair and loopback")

type labLink struct {
	Index       int    `json:"ifindex"`
	Name        string `json:"ifname"`
	Link        string `json:"link"`
	LinkType    string `json:"link_type"`
	Master      string `json:"master"`
	RemoteNS    *int   `json:"link_netnsid"`
	Information struct {
		Kind string `json:"info_kind"`
	} `json:"linkinfo"`
}

// IsolatedLink checks that both ends of the enrolled veth are in the same
// separate namespace, with no other links through which to reach management.
// Its result identifies the enrolled link followed by its peer.
func (o *LocalInterfaceOpener) IsolatedLink(ctx context.Context, resource intent.ResourceID) ([2]int, error) {
	current, err := os.Stat("/proc/thread-self/ns/net")
	if err != nil {
		return [2]int{}, ErrLabIsolation
	}
	initial, err := os.Stat("/proc/1/ns/net")
	if err != nil || os.SameFile(current, initial) {
		return [2]int{}, ErrLabIsolation
	}
	data, err := o.read(ctx, "-json", "-details", "link", "show")
	if err != nil {
		return [2]int{}, err
	}
	var links []labLink
	if json.Unmarshal(data, &links) != nil || len(links) != 3 {
		return [2]int{}, ErrLabIsolation
	}
	var selected, peer labLink
	loopback := false
	name := string(o.bindings[resource])
	for _, link := range links {
		if link.Name == "lo" && link.LinkType == "loopback" {
			loopback = true
			continue
		}
		if link.Information.Kind != "veth" || link.RemoteNS != nil || link.Master != "" {
			return [2]int{}, ErrLabIsolation
		}
		if link.Name == name {
			selected = link
		} else {
			peer = link
		}
	}
	if !loopback || selected.Index <= 0 || peer.Index <= 0 || selected.Index == peer.Index || selected.Link != peer.Name || peer.Link != selected.Name {
		return [2]int{}, ErrLabIsolation
	}
	return [2]int{selected.Index, peer.Index}, nil
}
