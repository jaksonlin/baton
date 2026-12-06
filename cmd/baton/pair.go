package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"

	"baton/internal/config"
	"baton/internal/crypto"
	"baton/internal/rpc"
)

func runPair(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cfgPath := fs.String("config", config.DefaultConfigPath(), "Client config TOML path")
	invite := fs.String("invite", "", "Pairing URI (baton://pair?url=...&pub=...&code=...)")
	serverURL := fs.String("server", "", "Baton server URL (e.g. http://10.66.66.1:8080)")
	code := fs.String("code", "", "One-time pairing code (e.g. 7K4M-9P2Q)")
	pubKey := fs.String("pubkey", "", "Optional pinned server_pubkey (auto-fetched if empty)")
	devID := fs.String("id", "", "Optional preferred device slug")
	devName := fs.String("name", "", "Optional device display name (defaults to hostname)")
	clientName := fs.String("client", "mixed", "Default IDE client (antigravity/cursor/mixed)")
	listenFlag := fs.String("listen", "", "Optional local daemon listen_addr")
	if err := fs.Parse(args); err != nil {
		return err
	}

	sURL := strings.TrimSpace(*serverURL)
	sPub := strings.TrimSpace(*pubKey)
	sCode := strings.TrimSpace(*code)

	if inv := strings.TrimSpace(*invite); inv != "" {
		u, pub, c, err := rpc.ParsePairURI(inv)
		if err != nil {
			return err
		}
		if sURL == "" {
			sURL = u
		}
		if sPub == "" {
			sPub = pub
		}
		if sCode == "" {
			sCode = c
		}
	}

	normURL, err := rpc.NormalizeServerURL(sURL)
	if err != nil {
		return err
	}
	if sCode == "" {
		return fmt.Errorf("--code or --invite is required")
	}

	var fp string
	if sPub == "" {
		info, err := rpc.FetchServerPubKey(ctx, normURL, nil)
		if err != nil {
			return err
		}
		sPub = info.ServerPubKey
		fp = info.Fingerprint
	} else {
		parsedPub, err := crypto.DecodePublicKey(sPub)
		if err != nil {
			return err
		}
		fp = rpc.PubKeyFingerprint(parsedPub)
	}

	name := strings.TrimSpace(*devName)
	if name == "" {
		name, _ = os.Hostname()
	}

	claimed, err := rpc.ClaimPairing(ctx, normURL, sPub, rpc.PairClaimRequest{
		Code:          sCode,
		DeviceID:      strings.TrimSpace(*devID),
		DeviceName:    name,
		OS:            runtime.GOOS,
		DefaultClient: strings.TrimSpace(*clientName),
	}, nil)
	if err != nil {
		return err
	}

	cfg, _, err := config.LoadClientConfigOptional(*cfgPath)
	if err != nil {
		return err
	}
	cfg.ServerURL = normURL
	cfg.ServerPubKey = sPub
	cfg.DeviceToken = claimed.Token
	if strings.TrimSpace(*listenFlag) != "" {
		cfg.ListenAddr = strings.TrimSpace(*listenFlag)
	}
	cfg.ApplyDefaults()
	if err := config.SaveClientConfig(*cfgPath, cfg); err != nil {
		return err
	}

	fmt.Fprintf(stdout, "paired device_id=%s server=%s pubkey_fp=%s saved=%s\n",
		claimed.Device.ID, normURL, fp, config.ExpandHome(*cfgPath))
	return nil
}
