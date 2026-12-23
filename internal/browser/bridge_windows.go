//go:build windows

package browser

import "context"

func (b *Bridge) Start(_ context.Context) error {
	b.init()
	return nil
}

func NotifySwitchChange(_ string) {}

func QueryStatus(_ string) BridgeStatus {
	return BridgeStatus{ConnectedProfiles: []ProfileInfo{}}
}
