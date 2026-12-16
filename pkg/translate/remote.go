package translate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/mrpoundsign/TownCrier/pkg/remote"
)

func (s *Service) translateRemote(ctx context.Context, text string, opts Options) (Result, error) {
	endpoint, err := remote.NormalizeEndpoint(opts.EndpointURL)
	if err != nil {
		return Result{}, err
	}

	model := strings.TrimSpace(opts.Model)

	reqBody, err := json.Marshal(remote.TranslateRequest{
		Text:           text,
		SourceLang:     opts.SourceLang,
		TargetLang:     opts.TargetLang,
		Model:          model,
		ForceTranslate: opts.ForceTranslate,
	})
	if err != nil {
		return Result{}, err
	}

	s.mu.Lock()
	cli := s.client
	s.mu.Unlock()
	if cli == nil {
		cli = &http.Client{Timeout: 15 * time.Second}
	} else if dl, hasDeadline := ctx.Deadline(); hasDeadline && cli.Timeout > 0 && time.Until(dl) > cli.Timeout {
		cloned := *cli
		cloned.Timeout = 0
		cli = &cloned
	}

	for {
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/v1/translate", bytes.NewReader(reqBody))
		if reqErr != nil {
			return Result{}, reqErr
		}
		req.Header.Set("Content-Type", "application/json")
		if tok := strings.TrimSpace(opts.APIKey); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}

		resp, doErr := cli.Do(req)
		if doErr != nil {
			return Result{}, fmt.Errorf("remote translate request failed: %w", doErr)
		}

		if resp.StatusCode == http.StatusUnauthorized {
			remote.DrainAndCloseBody(resp.Body)
			return Result{}, markHardQuotaOrAuth(errors.New("remote translate unauthorized: check auth token"))
		}

		if resp.StatusCode == http.StatusServiceUnavailable {
			var info remote.InfoResponse
			_ = json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&info)
			remote.DrainAndCloseBody(resp.Body)
			// Model is downloading or loading on the server: wait until ctx deadline or ready.
			select {
			case <-ctx.Done():
				busyModel := strings.TrimSpace(info.TranslateModel)
				if busyModel == "" {
					busyModel = model
				}
				if busyModel == "" {
					busyModel = "server-configured"
				}
				return Result{}, fmt.Errorf("remote translate model %q busy (%s): %w", busyModel, info.State, ctx.Err())
			case <-time.After(750 * time.Millisecond):
				continue
			}
		}

		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		remote.DrainAndCloseBody(resp.Body)
		if readErr != nil {
			return Result{}, readErr
		}
		if resp.StatusCode != http.StatusOK {
			return Result{}, fmt.Errorf("remote translate HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}

		var out remote.TranslateResponse
		if decErr := json.Unmarshal(raw, &out); decErr != nil {
			return Result{}, fmt.Errorf("decode remote translate response: %w", decErr)
		}
		return Result{
			TranslatedText: out.TranslatedText,
			SourceLang:     out.SourceLang,
			Provider:       ProviderRemote,
		}, nil
	}
}
