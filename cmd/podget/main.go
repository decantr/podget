package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"podget/internal/cut"
	"podget/internal/fetch"
	"podget/internal/sponsorblock"
	"podget/internal/store"
	"podget/internal/web"
)

// Set at build time with -ldflags "-X main.version=...".
var version = "dev"

// Shorter than docker's default 10s stop grace period, so it finishes before SIGKILL.
const shutdown_timeout = 8 * time.Second

func main() {
	data_dir := flag.String("data", envOr("PODGET_DATA", "/var/lib/podget"), "folder for feeds.json and episode metadata")
	media_dir := flag.String("media", envOr("PODGET_MEDIA", ""), "folder for the audio, one folder per show; default <data>/media")
	listen := flag.String("listen", envOr("PODGET_LISTEN", "127.0.0.1:8080"), "address to serve on")
	interval := flag.Duration("interval", 3*time.Hour, "time between checks for new episodes")
	base_url := flag.String("base-url", envOr("PODGET_BASE_URL", ""), "public URL of this server; by default taken from each request")
	ytdlp := flag.String("yt-dlp", "yt-dlp", "yt-dlp command")
	ffmpeg := flag.String("ffmpeg", "ffmpeg", "ffmpeg command, for cutting sponsor segments")
	ffprobe := flag.String("ffprobe", "ffprobe", "ffprobe command")
	max_wait := flag.Duration("sponsorblock-wait", 24*time.Hour, "how long a new episode waits for SponsorBlock segments before it is published uncut")
	healthcheck := flag.Bool("healthcheck", false, "check that the server at -listen is up, then exit")
	flag.Parse()

	if *healthcheck {
		if err := checkHealth(*listen); err != nil {
			log.Fatal(err)
		}
		return
	}

	log.SetFlags(log.LstdFlags | log.LUTC)

	feed_store, err := store.Open(filepath.Join(*data_dir, "feeds.json"))
	if err != nil {
		log.Fatal(err)
	}
	if *media_dir == "" {
		*media_dir = filepath.Join(*data_dir, "media")
	}
	feed_fetcher := fetch.New(feed_store, fetch.Config{
		DataDir:      *data_dir,
		MediaDir:     *media_dir,
		Ytdlp:        *ytdlp,
		Cutter:       cut.Cutter{FFmpeg: *ffmpeg, FFprobe: *ffprobe},
		SponsorBlock: sponsorblock.New(),
		MaxWait:      *max_wait,
	})
	if err := feed_fetcher.Prepare(); err != nil {
		log.Fatal(err)
	}

	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go feed_fetcher.Run(ctx)
	go feed_fetcher.Schedule(ctx, *interval)

	server := &http.Server{
		Handler:           web.New(feed_store, feed_fetcher, *base_url),
		ReadHeaderTimeout: 10 * time.Second,
	}

	log.Printf("podget %s on http://%s, data in %s, audio in %s, checking every %s", version, *listen, *data_dir, *media_dir, *interval)
	if err := serve(ctx, server, listener); err != nil {
		log.Fatal(err)
	}
	log.Print("stopped")
}

func serve(ctx context.Context, server *http.Server, listener net.Listener) error {
	errs := make(chan error, 1)
	go func() { errs <- server.Serve(listener) }()

	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
	}

	shutdown_ctx, cancel := context.WithTimeout(context.Background(), shutdown_timeout)
	defer cancel()
	if err := server.Shutdown(shutdown_ctx); err != nil {
		return err
	}
	if err := <-errs; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func envOr(key string, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func checkHealth(listen string) error {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	if host == "" || net.ParseIP(host).IsUnspecified() {
		host = "127.0.0.1"
	}

	client := http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + net.JoinHostPort(host, port) + "/up")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("health check: %s", response.Status)
	}
	return nil
}
