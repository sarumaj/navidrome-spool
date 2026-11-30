// SPDX-License-Identifier: GPL-3.0-or-later

package config

import "net"

func netIP(s string) net.IP { return net.ParseIP(s) }
