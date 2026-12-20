package main

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/16deng/bean-agent/internal/profile"
)

const loginUsage = "usage: bean login --server URL --token TOKEN [--prefix-key ctrl+a] [--vault DIR] | bean login URL TOKEN"

func runLogin(args []string, out io.Writer) error {
	var server, token, prefixKey, vault string
	var positional []string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--server", "--url":
			if i+1 >= len(args) {
				return errors.New(loginUsage)
			}
			i++
			server = args[i]
		case "--token":
			if i+1 >= len(args) {
				return errors.New(loginUsage)
			}
			i++
			token = args[i]
		case "--prefix-key":
			if i+1 >= len(args) {
				return errors.New(loginUsage)
			}
			i++
			prefixKey = args[i]
		case "--vault":
			if i+1 >= len(args) {
				return errors.New(loginUsage)
			}
			i++
			vault = args[i]
		default:
			if strings.HasPrefix(args[i], "-") {
				return errors.New(loginUsage)
			}
			positional = append(positional, args[i])
		}
	}
	if len(positional) == 2 && server == "" && token == "" {
		server, token = positional[0], positional[1]
	} else if len(positional) != 0 {
		return errors.New(loginUsage)
	}
	if strings.TrimSpace(server) == "" || strings.TrimSpace(token) == "" {
		return errors.New(loginUsage)
	}
	u, err := url.Parse(server)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("server must be an http(s) URL")
	}
	if prefixKey != "" {
		if _, _, ok := profile.ParsePrefixKey(prefixKey); !ok {
			return errors.New("prefix key must be ctrl+a .. ctrl+z")
		}
	}
	path, err := profile.DefaultPath()
	if err != nil {
		return err
	}
	p, err := profile.Load(path)
	if err != nil {
		return err
	}
	p.ServerURL = strings.TrimRight(server, "/")
	p.Token = token
	if prefixKey != "" {
		_, name, _ := profile.ParsePrefixKey(prefixKey)
		p.PrefixKey = name
	}
	if vault != "" {
		p.QBase.VaultDir = vault
	}
	if err := profile.Save(path, p); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "saved profile %s (server %s)\n", path, p.ServerURL)
	return err
}
