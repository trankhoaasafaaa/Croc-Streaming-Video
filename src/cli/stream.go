package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/schollz/croc/v11/internal/cli"
	"github.com/schollz/croc/v11/src/models"
	"github.com/schollz/croc/v11/src/screenshare"
	"golang.org/x/term"
)

func streamCommand() *cli.Command {
	flags := func() []cli.Flag {
		return []cli.Flag{
			&cli.StringFlag{Name: "relay", Usage: "Croc relay host:port (same address on both peers)", EnvVars: []string{"CROC_RELAY"}},
			&cli.StringFlag{Name: "pass", Usage: "Croc relay admission password; prefer CROC_PASS"},
		}
	}
	return &cli.Command{
		Name: "stream", Usage: "share or view a live Windows desktop through Croc",
		Subcommands: []*cli.Command{
			{
				Name: "send", Usage: "capture and share the primary Windows desktop",
				Flags: append(flags(),
					&cli.IntFlag{Name: "screen", Value: 1, Usage: "display number (1: primary display)"},
					&cli.BoolFlag{Name: "fixed", Usage: "hold the 720p/15 FPS/1.2 Mbps profile for comparison"}),
				Action: streamSend,
			},
			{
				Name: "receive", Usage: "join a screen session and open FFplay",
				Flags: flags(), Action: streamReceive,
			},
		},
	}
}

func streamOptions(c *cli.Context) (screenshare.Options, error) {
	if c.NArg() != 0 {
		return screenshare.Options{}, errors.New("unexpected arguments; enter the receive code at the prompt or via CROC_STREAM_CODE")
	}
	address, password := c.String("relay"), c.String("pass")
	if address == "" {
		address = c.String("ip")
	}
	if address == "" {
		return screenshare.Options{}, errors.New("specify a compatible Croc relay with --relay host:port")
	}
	if !c.IsSet("pass") {
		if fromEnv, ok := os.LookupEnv("CROC_PASS"); ok {
			password = fromEnv
		} else {
			// The relay command uses this same global flag's default.
			password = models.DEFAULT_PASSPHRASE
		}
	}
	return screenshare.Options{Address: address, Password: password, Status: os.Stderr}, nil
}

func streamSend(c *cli.Context) error {
	options, err := streamOptions(c)
	if err != nil {
		return err
	}
	return screenshare.Send(c.Context, options, c.Int("screen"), c.Bool("fixed"))
}

func streamReceive(c *cli.Context) error {
	options, err := streamOptions(c)
	if err != nil {
		return err
	}
	return screenshare.Receive(c.Context, options, readStreamCode)
}

func readStreamCode() (string, error) {
	if code := strings.TrimSpace(os.Getenv("CROC_STREAM_CODE")); code != "" {
		return code, nil
	}
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, "Croc screen receive code (hidden): ")
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", fmt.Errorf("read receive code: %w", err)
		}
		code := strings.TrimSpace(string(b))
		clear(b)
		return code, nil
	}
	b, err := io.ReadAll(io.LimitReader(bufio.NewReader(os.Stdin), 257))
	if err != nil {
		return "", fmt.Errorf("read receive code: %w", err)
	}
	if len(b) > 256 {
		return "", errors.New("screen receive code exceeds 256 bytes")
	}
	return strings.TrimSpace(string(b)), nil
}
