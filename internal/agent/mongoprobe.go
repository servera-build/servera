package agent

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/servera-build/servera/internal/protocol"
)

// mongoVersionRe reads "db version v9.0.9", the first line of mongod --version.
var mongoVersionRe = regexp.MustCompile(`(?m)^db version v(\d+\.\d+\.\d+)`)

// MongoProbe runs a MongoDB image once to read its server's version (ADR 0027).
func (r *Runtime) MongoProbe(ctx context.Context, req protocol.MongoProbeRequest) (*protocol.MongoProbeResult, error) {
	out, errOut, err := r.runProbe(ctx, req.Image, nil, "mongod --version", "", 2*time.Minute)
	if err != nil {
		return nil, err
	}
	m := mongoVersionRe.FindStringSubmatch(out)
	if m == nil {
		msg := strings.TrimSpace(lastLines(errOut, 3))
		if msg != "" {
			msg = ": " + msg
		}
		return nil, fmt.Errorf("%s has no MongoDB server%s", req.Image, msg)
	}
	return &protocol.MongoProbeResult{Version: m[1]}, nil
}
