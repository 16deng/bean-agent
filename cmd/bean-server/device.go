package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

const deviceUsage = "devices pair DEVICE [TTL] | devices revoke DEVICE GENERATION"
const workerEligibleUsage = "worker eligible-runs --url URL --state DIRECTORY --project PROJECT --harness HARNESS --role ROLE --kind execute|review"

func manageDevice(ctx context.Context, c client.Client, args []string, out io.Writer) error {
	if len(args) < 2 || !domain.ValidRequestKey(args[1]) {
		return errors.New(deviceUsage)
	}
	switch args[0] {
	case "pair":
		if len(args) > 3 {
			return errors.New(deviceUsage)
		}
		var ttl int
		if len(args) == 3 {
			var err error
			ttl, err = strconv.Atoi(args[2])
			if err != nil || strings.Trim(args[2], "0123456789") != "" || ttl < 0 || ttl > 300 {
				return domain.Invalid
			}
		}
		p, err := c.PairDevice(ctx, args[1], ttl)
		if err != nil {
			return err
		}
		if json.NewEncoder(out).Encode(p) != nil {
			return errors.New("could not deliver private pairing envelope; issue a replacement code")
		}
		return nil
	case "revoke":
		if len(args) != 3 {
			return errors.New(deviceUsage)
		}
		if err := c.RevokeDevice(ctx, args[1], args[2]); err != nil {
			return err
		}
		if json.NewEncoder(out).Encode(map[string]bool{"revoked": true}) != nil {
			return errors.New("device revoked but could not write confirmation")
		}
		return nil
	}
	return errors.New(deviceUsage)
}
