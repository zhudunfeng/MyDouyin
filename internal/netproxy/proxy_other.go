//go:build (!darwin && !windows) || ios

package netproxy

func readSystemProxies() systemProxies { return systemProxies{} }
