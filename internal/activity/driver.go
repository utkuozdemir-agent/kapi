//go:build !js

package activity

import _ "modernc.org/sqlite" // register pure-Go sqlite driver

const driverName = "sqlite"
