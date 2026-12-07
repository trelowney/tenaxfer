//go:build linux && amd64

package engine

import _ "embed"

//go:embed par2bin/par2cmdline-turbo-1.5.0-linux-amd64.zip
var par2Zip []byte

const (
	par2Name      = "par2"
	par2Dst       = "par2-1.5.0"
	par2ExeSHA256 = "52d11dcddaa0bb07f2131daca6ec2aa4a99b83498929a7cdc97d6d3868a76f84"
)
