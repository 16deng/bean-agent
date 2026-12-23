package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/profile"
)

const ctlUsage = `bean ctl - low-level debugging commands

Usage:
  bean ctl call METHOD PATH [JSON]
  bean ctl get PATH
  bean ctl post PATH [JSON]
  bean ctl put PATH [JSON]
  bean ctl profile`

func clientFromProfile() (client.Client, error) {
	path, err := profile.DefaultPath()
	if err != nil {
		return client.Client{}, err
	}
	p, err := profile.Load(path)
	if err != nil {
		return client.Client{}, err
	}
	addr := os.Getenv("BEAN_ADDR")
	if addr == "" && p.ServerURL != "" {
		u, err := url.Parse(p.ServerURL)
		if err != nil || u.Host == "" {
			return client.Client{}, errors.New("invalid server_url in profile")
		}
		addr = u.Host
	}
	if addr == "" {
		addr = "127.0.0.1:8389"
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return client.Client{}, errors.New("server address must be host:port")
	}
	token := os.Getenv("BEAN_TOKEN")
	if token == "" {
		token = p.Token
	}
	if token == "" {
		return client.Client{}, errors.New("not logged in: run bean login first")
	}
	return client.Client{Addr: addr, Token: token}, nil
}

func runCtl(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := fmt.Fprintln(out, ctlUsage)
		return err
	}
	switch args[0] {
	case "profile":
		path, err := profile.DefaultPath()
		if err != nil {
			return err
		}
		p, err := profile.Load(path)
		if err != nil {
			return err
		}
		redacted := p
		if redacted.Token != "" {
			redacted.Token = "<redacted>"
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Path    string          `json:"path"`
			Profile profile.Profile `json:"profile"`
		}{Path: path, Profile: redacted})
	case "call":
		if len(args) < 3 || len(args) > 4 {
			return errors.New("usage: bean ctl call METHOD PATH [JSON]")
		}
		return ctlCall(args[1], args[2], args[3:], in, out)
	case "get":
		if len(args) != 2 {
			return errors.New("usage: bean ctl get PATH")
		}
		return ctlCall("GET", args[1], nil, in, out)
	case "post":
		if len(args) < 2 || len(args) > 3 {
			return errors.New("usage: bean ctl post PATH [JSON]")
		}
		return ctlCall("POST", args[1], args[2:], in, out)
	case "put":
		if len(args) < 2 || len(args) > 3 {
			return errors.New("usage: bean ctl put PATH [JSON]")
		}
		return ctlCall("PUT", args[1], args[2:], in, out)
	default:
		return fmt.Errorf("unknown ctl command %q\n%s", args[0], ctlUsage)
	}
}

func ctlCall(method, path string, bodyArgs []string, in io.Reader, out io.Writer) error {
	if !strings.HasPrefix(path, "/") {
		return errors.New("path must start with /")
	}
	var body any
	if len(bodyArgs) == 1 {
		if err := json.Unmarshal([]byte(bodyArgs[0]), &body); err != nil {
			return fmt.Errorf("invalid JSON body: %w", err)
		}
	}
	c, err := clientFromProfile()
	if err != nil {
		return err
	}
	raw, err := c.Call(context.Background(), strings.ToUpper(method), path, body)
	if len(raw) > 0 {
		if _, w := out.Write(raw); w != nil {
			return w
		}
		if len(raw) > 0 && raw[len(raw)-1] != '\n' {
			fmt.Fprintln(out)
		}
	}
	return err
}
