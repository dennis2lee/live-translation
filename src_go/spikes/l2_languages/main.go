// Command l2_languages streams a fixture through the real translator, on
// either provider, and prints what was heard and what came back. It answers
// "does this provider handle this language, as source and as target" without
// opening the app.
//
//	go run ./spikes/l2_languages -provider gemini -target gu
//	go run ./spikes/l2_languages -provider openai -fixture es.wav -target ko
//	go run ./spikes/l2_languages -target es -fragments
//
// -fragments prints every caption fragment as it arrives — its gap from the
// one before, its length in runes, and whether it brought its own leading
// space — and a summary. That is what the caption buffer's timings and its
// join rule were measured against for Korean and English (RESULTS.md).
//
// The key comes from the same chain as the app's (environment, encrypted
// store, Keychain) for the provider named.
package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/dennis2lee/live-translation/src_go/internal/audio"
	"github.com/dennis2lee/live-translation/src_go/internal/config"
	"github.com/dennis2lee/live-translation/src_go/internal/translator"
)

func readWAV(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pos := 12
	for pos+8 <= len(raw) {
		id := string(raw[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
		if id == "data" {
			return raw[pos+8 : min(pos+8+size, len(raw))], nil
		}
		pos += 8 + size + size%2
	}
	return nil, errors.New("no data chunk")
}

// envKey reads NAME= from a .env file, for an OpenAI key kept only there.
func envKey(path, name string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), name+"="); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}

func main() {
	provider := flag.String("provider", "gemini", "gemini or openai")
	fixture := flag.String("fixture", "../spikes/fixtures/ko_fixture.wav", "16 kHz mono WAV")
	seconds := flag.Float64("seconds", 25, "how much of the fixture to send")
	target := flag.String("target", "en", "bare target language code")
	envFile := flag.String("env", "../.env", "fallback .env for OPENAI_API_KEY")
	fragments := flag.Bool("fragments", false, "print each output fragment and a timing summary")
	flag.Parse()

	key := config.LoadKey(config.Provider(*provider))
	if key == "" && *provider == translator.ProviderOpenAI {
		key = envKey(*envFile, "OPENAI_API_KEY")
	}
	if key == "" {
		fmt.Fprintln(os.Stderr, "no key for", *provider)
		os.Exit(1)
	}
	pcm, err := readWAV(*fixture)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if n := int(*seconds * audio.TargetRate * 2); n < len(pcm) {
		pcm = pcm[:n]
	}

	var (
		mu             sync.Mutex
		source, output strings.Builder
		speech         int
		started        = time.Now()
		failed         string
		lastFragment   time.Time
		gaps, lengths  []float64
		spaced, total  int
		splitMarks     int
	)
	ring := audio.NewRing(audio.TargetRate * 2 * 10)
	tr, err := translator.New(translator.Options{
		Ring:     ring,
		APIKey:   key,
		Provider: *provider,
		Session:  translator.SessionConfig{TargetLanguageCode: *target},
		Callbacks: translator.Callbacks{
			OnSource: func(t string) { mu.Lock(); source.WriteString(t); mu.Unlock() },
			OnTarget: func(t string) {
				mu.Lock()
				defer mu.Unlock()
				output.WriteString(t)
				if !*fragments {
					return
				}
				now := time.Now()
				gap := 0.0
				if !lastFragment.IsZero() {
					gap = now.Sub(lastFragment).Seconds() * 1000
					gaps = append(gaps, gap)
				}
				lastFragment = now
				n := float64(len([]rune(t)))
				lengths = append(lengths, n)
				total++
				if strings.HasPrefix(t, " ") {
					spaced++
				}
				if r := []rune(strings.TrimLeft(t, " ")); len(r) > 0 && unicode.IsMark(r[0]) {
					splitMarks++
				}
				fmt.Printf("[%5.2f] +%5.0f ms %3.0f runes %q\n", now.Sub(started).Seconds(), gap, n, t)
			},
			OnAudio: func(b []byte) { mu.Lock(); speech += len(b); mu.Unlock() },
			OnState: func(s translator.State, detail string) {
				fmt.Printf("[%5.2f] state %s %s\n", time.Since(started).Seconds(), s, detail)
				if s == translator.StateError {
					mu.Lock()
					failed = detail
					mu.Unlock()
				}
			},
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "translator:", err)
		os.Exit(1)
	}
	if err := tr.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "start:", err)
		os.Exit(1)
	}
	stream := append(append([]byte(nil), pcm...), make([]byte, audio.TargetRate*2*4)...)
	next := time.Now()
	for i := 0; i < len(stream); i += 3200 {
		ring.Write(stream[i:min(i+3200, len(stream))])
		next = next.Add(100 * time.Millisecond)
		time.Sleep(time.Until(next))
	}
	tr.Stop()

	mu.Lock()
	defer mu.Unlock()
	fmt.Printf("\nprovider %s, target %s, %.1f s of speech back\n", *provider, *target,
		float64(speech)/(audio.TranslatedRate*2))
	fmt.Printf("heard:      %s\n", source.String())
	fmt.Printf("translated: %s\n", output.String())
	if *fragments && total > 0 {
		fmt.Printf("fragments:  %d, median %.0f runes, median gap %.0f ms, "+
			"%d of %d with a leading space, %d starting on a mark\n",
			total, median(lengths), median(gaps), spaced, total, splitMarks)
	}
	if failed != "" {
		fmt.Printf("error:      %s\n", failed)
		os.Exit(1)
	}
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[len(s)/2]
}
