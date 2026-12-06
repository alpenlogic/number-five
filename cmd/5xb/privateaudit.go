package main

// auditConfig selects a private switch's call audit (§9). Only the
// production build with the privateaudit tag implements it; every other
// build refuses a mode other than off.
type auditConfig struct {
	// Mode is off (the default), plaintext or encrypted.
	Mode string `json:"mode,omitempty"`
	// Directory holds the audit files: created 0700 when missing, otherwise
	// a directory of the switch user's with no group or other access.
	Directory string `json:"directory,omitempty"`
	// RecipientCertificate is the encrypted mode's PEM certificate or public
	// key file, never a private key. Changing it takes a restart.
	RecipientCertificate string `json:"recipientCertificate,omitempty"`
}

func (a auditConfig) enabled() bool { return a.Mode != "" && a.Mode != "off" }
