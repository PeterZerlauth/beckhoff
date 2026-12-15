package ams

import (
	"fmt"
	"strconv"
	"strings"
)

// FromBytes copies the six bytes of netId into n.
func (n *NetId) FromBytes(netId []byte) {
	*n = NetId(netId)
}

// String formats the NetId as six decimal bytes separated by dots,
// like "192.168.1.1.1.1".
func (n NetId) String() string {
	return fmt.Sprintf("%d.%d.%d.%d.%d.%d",
		n[0], n[1], n[2], n[3], n[4], n[5])
}

// ParseNetId parses a dotted string like "1.2.3.4.5.6" into a NetId.
func ParseNetId(s string) (NetId, error) {
	var n NetId

	parts := strings.Split(s, ".")
	if len(parts) != 6 {
		return n, fmt.Errorf("invalid NetId format")
	}

	for i := 0; i < 6; i++ {
		v, err := strconv.Atoi(parts[i])
		if err != nil || v < 0 || v > 255 {
			return n, fmt.Errorf("invalid value: %s", parts[i])
		}
		n[i] = byte(v)
	}

	return n, nil
}
