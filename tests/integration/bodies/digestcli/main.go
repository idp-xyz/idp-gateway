// Command digestcli reads a gateway /config_dump on stdin and prints the digest the publisher compares (gatewayconfig.PublishedDigest).
// Used by tests/integration/bodies/run.py digest.
package main

import (
	"fmt"
	"io"
	"os"

	"go.idp.xyz/idp-gateway/internal/gatewayconfig/domain"
)

func main() {
	dump, err := io.ReadAll(os.Stdin)
	if err == nil {
		var d string
		if d, err = domain.PublishedDigest(dump); err == nil {
			fmt.Println(d)
			return
		}
	}
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
