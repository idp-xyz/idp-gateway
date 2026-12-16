package container

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestGatewayLogDriverIsTheDriverOfTheOneGatewayContainerOfTheProject(t *testing.T) {
	id := strings.Repeat("b", 64)
	for name, c := range map[string]struct {
		ps, inspect string
		inspectErr  error
		want        string
		fails       bool
	}{
		"local":              {ps: id + "\n", inspect: "local\n", want: "local"},
		"a warning first":    {ps: "WARNING: x\n" + id + "\n", inspect: "WARNING: y\nsyslog\n", want: "syslog"},
		"no gateway":         {ps: "", fails: true},
		"two gateways":       {ps: id + "\n" + strings.Repeat("c", 64) + "\n", fails: true},
		"docker fails":       {ps: id + "\n", inspect: "Error: no such object\n", inspectErr: errors.New("exit status 1"), fails: true},
		"an unexpected line": {ps: id + "\n", inspect: "{{ unexpected }}\n", fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			var asked [][]string
			pool, err := NewPool(PoolConfig{Project: "idp-gateway-pool", Timeout: time.Minute, Docker: func(_ context.Context, _ []string, argv ...string) (string, error) {
				asked = append(asked, argv)
				if argv[0] == "ps" {
					if !slices.Contains(argv, "label=com.docker.compose.service=agentgateway") || !slices.Contains(argv, "label=com.docker.compose.project=idp-gateway-pool") {
						t.Errorf("ps must name the project and the service: %v", argv)
					}
					return c.ps, nil
				}
				return c.inspect, c.inspectErr
			}})
			if err != nil {
				t.Fatal(err)
			}
			got, err := pool.GatewayLogDriver(context.Background())
			if (err != nil) != c.fails || got != c.want {
				t.Fatalf("%q, %v", got, err)
			}
		})
	}
}
