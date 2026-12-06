//go:build privateaudit && !production

package main

// The privateaudit tag is valid only together with the production tag: a
// developer build already records development journals.
var _ = privateauditRequiresTheProductionTag
