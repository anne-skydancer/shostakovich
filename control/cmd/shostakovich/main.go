// SPDX-License-Identifier: GPL-3.0-only

// Command shostakovich provides full CLI parity with the Web UI for first-owner
// setup, station creation, Storage -> Artist -> Album Folder hierarchy scanning,
// Broadcast-Unit playlist & schedule management, unit-aware queue controls,
// off-jail/off-chroot storage preparation, and opt-in metadata services.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/anne-skydancer/shostakovich/control/internal/db"
	"github.com/anne-skydancer/shostakovich/control/internal/ops"
	"github.com/anne-skydancer/shostakovich/control/internal/playlist"
	"github.com/anne-skydancer/shostakovich/control/internal/podcast"
	"github.com/anne-skydancer/shostakovich/control/internal/qualify"
	"github.com/anne-skydancer/shostakovich/control/internal/runner"
	"github.com/anne-skydancer/shostakovich/control/internal/state"
	"github.com/anne-skydancer/shostakovich/control/internal/storage"
	"github.com/anne-skydancer/shostakovich/control/internal/web"
)

const version = "0.1.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(0)
	}

	switch os.Args[1] {
	case "version", "--version", "-V":
		fmt.Printf("shostakovich %s (GPL-3.0-only)\n", version)

	case "setup":
		fs := flag.NewFlagSet("setup", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		email := fs.String("email", "", "Initial owner email address")
		name := fs.String("name", "Platform Owner", "Owner display name")
		password := fs.String("password", "", "Initial owner password (min 10 chars)")
		host := fs.String("host", "localhost", "Public server hostname (used for http(s)://<host>/<station>/stream/<mount>)")
		_ = fs.Parse(os.Args[2:])

		store, err := state.Open(*dataDir, *host)
		if err != nil {
			fatal(err)
		}
		codes, err := store.ClaimInitialOwner("", true, *email, *name, *password, *host)
		if err != nil {
			fatal(err)
		}
		fmt.Println("Platform claimed! Web setup routes are now permanently disabled.")
		fmt.Println("Save these 8 one-time offline recovery codes in a safe place:")
		for i, c := range codes {
			fmt.Printf("  %d. %s\n", i+1, c)
		}

	case "station":
		runStationSubcommand(os.Args[2:])

	case "library":
		runLibrarySubcommand(os.Args[2:])

	case "playlist":
		runPlaylistSubcommand(os.Args[2:])

	case "queue":
		runQueueSubcommand(os.Args[2:])

	case "dsp":
		runDSPSubcommand(os.Args[2:])

	case "mount":
		runMountSubcommand(os.Args[2:])

	case "dj":
		runDJSubcommand(os.Args[2:])

	case "lua":
		runLuaSubcommand(os.Args[2:])

	case "cue":
		runCueSubcommand(os.Args[2:])

	case "podcast":
		runPodcastSubcommand(os.Args[2:])

	case "user":
		runUserSubcommand(os.Args[2:])

	case "backup":
		runBackupSubcommand(os.Args[2:])

	case "import-dry-run":
		fs := flag.NewFlagSet("import-dry-run", flag.ExitOnError)
		filePath := fs.String("file", "", "Exported station JSON file to analyze")
		_ = fs.Parse(os.Args[2:])
		raw, err := os.ReadFile(*filePath)
		if err != nil {
			fatal(err)
		}
		plan, err := ops.DryRunImportStationJSON(raw)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Dry-run plan for %q -> slug=%s preset=%s mapped_playlists=%d\n",
			plan.StationName, plan.SuggestedSlug, plan.SuggestedDSPPreset, len(plan.MappedPlaylists))
		for _, w := range plan.Warnings {
			fmt.Printf("  WARNING: %s\n", w)
		}

	case "storage":
		runStorageSubcommand(os.Args[2:])

	case "qualify":
		fs := flag.NewFlagSet("qualify", flag.ExitOnError)
		engineBin := fs.String("engine-bin", "", "Optional path to shostakovich-engine")
		icecastBin := fs.String("icecast-bin", "", "Optional path to icecast")
		nginxBin := fs.String("nginx-bin", "", "Optional path to nginx")
		_ = fs.Parse(os.Args[2:])

		rep, err := qualify.Run(context.Background(), qualify.Options{
			EngineBin:  *engineBin,
			IcecastBin: *icecastBin,
			NginxBin:   *nginxBin,
		})
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Shostakovich %s end-to-end live qualification PASSED (real_icecast=%v real_nginx=%v)\n",
			version, rep.UsedRealIcecast, rep.UsedRealNginx)
		for i, step := range rep.StepsCompleted {
			fmt.Printf("  [%d/%d] %s\n", i+1, len(rep.StepsCompleted), step)
		}
		fmt.Printf("  Streamed: classical.mp3=%dB (mp3lame_rs), general.mp3=%dB (rusty_mp3), radio.ogg=%dB (oxivorbis), recording=%s\n",
			rep.ClassicalMP3Bytes, rep.GeneralMP3Bytes, rep.OggVorbisBytes, rep.WebDJRecordedFile)

	case "migrate":
		fs := flag.NewFlagSet("migrate", flag.ExitOnError)
		dsn := fs.String("postgres-dsn", os.Getenv("SHOSTAKOVICH_POSTGRES_DSN"), "PostgreSQL DSN")
		_ = fs.Parse(os.Args[2:])
		if strings.TrimSpace(*dsn) == "" {
			fatal(fmt.Errorf("--postgres-dsn (or SHOSTAKOVICH_POSTGRES_DSN) is required"))
		}
		ctx := context.Background()
		conn, err := db.OpenPostgres(ctx, *dsn)
		if err != nil {
			fatal(err)
		}
		defer conn.Close()
		applied, err := db.ApplyMigrations(ctx, conn)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("PostgreSQL schema up to date (newly applied: %d -> %v)\n", len(applied), applied)

	case "metadata":
		runMetadataSubcommand(os.Args[2:])

	case "storage-example":
		cmds := storage.RenderHostSetupCommands(storage.OffJailRequest{
			OS:              storage.HostFreeBSDZFS,
			Access:          storage.AccessManaged,
			ContainerName:   "streaming-server",
			ContainerRoot:   "/usr/local/jails/streaming-server",
			HostPath:        "/tank/streaming-server/media",
			ZFSDataset:      "tank/streaming-server/media",
			InsideMountPath: "/var/db/shostakovich/locations/media",
			AppUID:          747,
			AppGID:          747,
			JailLayout:      storage.JailConfD,
		})
		fmt.Print(cmds)

	default:
		printUsage()
	}
}

func runStationSubcommand(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: shostakovich station <create|list> [flags]")
		os.Exit(1)
	}

	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("station create", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
		slug := fs.String("slug", "", "URL-safe station slug (e.g. classical)")
		name := fs.String("name", "", "Station display name")
		genre := fs.String("genre", "Classical", "Station genre")
		timezone := fs.String("timezone", "UTC", "Station IANA timezone (e.g. Europe/Rome, America/New_York)")
		preset := fs.String("preset", "classical", "DSP preset (classical, general_radio, talk_podcast)")
		enableHLS := fs.Bool("hls", false, "Enable independent AAC-LC MPEG-TS HLS output")
		_ = fs.Parse(args[1:])

		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		if store.IsUnclaimed() {
			fatal(fmt.Errorf("claim the platform first with `shostakovich setup`"))
		}
		st, err := store.CreateStation(state.CreateStationInput{
			Slug:      *slug,
			Name:      *name,
			Genre:     *genre,
			Timezone:  *timezone,
			DSPPreset: *preset,
			EnableHLS: *enableHLS,
		})
		if err != nil {
			fatal(err)
		}
		if err := web.MaterializeStationArtifacts(store, *st, *runtimeDir); err != nil {
			fatal(err)
		}

		host := store.PublicHost()
		fmt.Printf("Created station %q (%s, tz=%s) — media folder: %s\n", st.Name, st.Slug, st.Timezone, st.MediaDir)
		for _, m := range st.Mounts {
			clean := strings.TrimPrefix(m.MountPath, "/")
			fmt.Printf("  Stream URL (HTTP):  http://%s/%s/stream/%s\n", host, st.Slug, clean)
			fmt.Printf("  Stream URL (HTTPS): https://%s/%s/stream/%s\n", host, st.Slug, clean)
		}
		if st.EnableHLS {
			fmt.Printf("  HLS URL:            http://%s/%s/hls/live.m3u8\n", host, st.Slug)
		}

	case "list":
		fs := flag.NewFlagSet("station list", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		_ = fs.Parse(args[1:])

		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		host := store.PublicHost()
		for _, st := range store.ListStations() {
			fmt.Printf("%s (%s) — tz=%s preset=%s playlists=%d http://%s/%s/stream/radio.mp3\n",
				st.Slug, st.Name, st.Timezone, st.DSPPreset, len(st.Playlists), host, st.Slug)
		}

	default:
		fmt.Println("Usage: shostakovich station <create|list> [flags]")
		os.Exit(1)
	}
}

func runLibrarySubcommand(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: shostakovich library <scan|analyze|quarantined> --station <slug>")
		os.Exit(1)
	}
	switch args[0] {
	case "scan":
		fs := flag.NewFlagSet("library scan", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		slug := fs.String("station", "", "Station slug")
		_ = fs.Parse(args[1:])

		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		cat, err := store.ScanStationCatalog(*slug)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Storage -> Artist -> Album Folder hierarchy (%d album folders):\n", len(cat.Albums))
		for _, alb := range cat.Albums {
			albLUFS := ""
			if alb.AlbumLUFS != nil {
				albLUFS = fmt.Sprintf(" [album=%.1f LUFS]", *alb.AlbumLUFS)
			}
			fmt.Printf("  [%s] %s -> %s (%d tracks)%s\n", alb.StorageName, alb.ArtistFolder, alb.AlbumFolder, len(alb.Tracks), albLUFS)
			for _, trk := range alb.Tracks {
				var flags []string
				if trk.TrackLUFS != nil {
					flags = append(flags, fmt.Sprintf("%.1f LUFS", *trk.TrackLUFS))
				}
				if trk.IsEncrypted {
					flags = append(flags, "ENCRYPTED - CANNOT PLAY")
				}
				if trk.IsClipped {
					flags = append(flags, fmt.Sprintf("CLIPPED (%d/2 airings)", trk.ClippedPlayCount))
				}
				meta := ""
				if len(flags) > 0 {
					meta = " [" + strings.Join(flags, ", ") + "]"
				}
				fmt.Printf("      %d.%02d %s%s\n", trk.DiscNumber, trk.TrackNumber, trk.Title, meta)
			}
		}

	case "analyze":
		fs := flag.NewFlagSet("library analyze", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
		engineBin := fs.String("engine-bin", "shostakovich-engine", "Path to shostakovich-engine")
		slug := fs.String("station", "", "Station slug")
		_ = fs.Parse(args[1:])

		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		st, err := store.GetStation(*slug)
		if err != nil {
			fatal(err)
		}
		tracks, clipped, encrypted, err := web.RunEngineLibraryAnalysis(store, *st, *runtimeDir, *engineBin)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("ITU-R BS.1770-4 analysis complete for %s: %d tracks analyzed, %d clipped, %d DRM-encrypted.\n",
			st.Slug, tracks, clipped, encrypted)

	case "quarantined":
		fs := flag.NewFlagSet("library quarantined", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		slug := fs.String("station", "", "Station slug")
		_ = fs.Parse(args[1:])

		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		list, err := store.ListFlaggedAndQuarantinedMedia(*slug)
		if err != nil {
			fatal(err)
		}
		for _, m := range list {
			status := "CLIPPED WARNING"
			if m.IsEncrypted {
				status = "ENCRYPTED (CANNOT PLAY)"
			} else if m.ClippedPlayCount >= 2 {
				status = "QUARANTINED (>=2 AIRINGS)"
			}
			fmt.Printf("%-26s peak=%+.1f dBTP plays=%d/2 %s\n", status, m.TruePeakDBFS, m.ClippedPlayCount, m.RelativePath)
		}

	default:
		fmt.Println("Usage: shostakovich library <scan|analyze|quarantined> --station <slug>")
		os.Exit(1)
	}
}

func runPlaylistSubcommand(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: shostakovich playlist <list|create> [flags]")
		os.Exit(1)
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("playlist list", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		slug := fs.String("station", "", "Station slug")
		_ = fs.Parse(args[1:])

		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		st, err := store.GetStation(*slug)
		if err != nil {
			fatal(err)
		}
		for _, pl := range st.Playlists {
			fmt.Printf("#%d %-26s mode=%-16s pure_random=%-5v prio=%-3d weight=%-3d pause=%dms schedules=%d\n",
				pl.ID, pl.Name, pl.PlayMode, pl.PureRandom, pl.Priority, pl.Weight, pl.InterAlbumPauseMs, len(pl.Schedules))
		}

	case "create":
		fs := flag.NewFlagSet("playlist create", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
		slug := fs.String("station", "", "Station slug")
		name := fs.String("name", "", "Playlist name")
		mode := fs.String("mode", "album_shuffle", "Play mode (track_shuffle, album_shuffle, track_sequential, album_sequential)")
		pureRandom := fs.Bool("pure-random", false, "Toggle memoryless 1/N pure random instead of deck-style shuffle")
		priority := fs.Int("priority", 10, "Strict priority tier (1..100; highest active tier wins)")
		weight := fs.Int("weight", 10, "Relative weight among equal-priority playlists (1..100)")
		artistFolder := fs.String("artist", "", "Optional Artist folder scope (e.g. Verdi, Queen)")
		albumFolder := fs.String("album", "", "Optional Album folder scope (e.g. Aida, Innuendo)")
		pauseMs := fs.Uint("pause-ms", 2500, "Breathing-room silence in ms between albums")
		avoidTrackMin := fs.Int("avoid-track-min", 180, "Track repeat cooldown in minutes")
		avoidAlbumMin := fs.Int("avoid-album-min", 720, "Album repeat cooldown in minutes")
		avoidArtistMin := fs.Int("avoid-artist-min", 60, "Artist repeat cooldown in minutes (0 to disable for single-artist specials)")
		avoidComposer := fs.Bool("avoid-composer", false, "Opt-in composer anti-repeat across performer folders")
		recurrence := fs.String("recurrence", "", "Optional schedule recurrence (daily, weekly, monthly_nth_weekday, monthly_day, once)")
		startLocal := fs.String("start", "", "Schedule start HH:MM in station timezone")
		endLocal := fs.String("end", "", "Schedule end HH:MM in station timezone (supports overnight e.g. 22:00 -> 02:00)")
		daysStr := fs.String("days", "", "Comma-separated weekdays (Sun,Mon,Tue,Wed,Thu,Fri,Sat)")
		weekInterval := fs.Int("week-interval", 1, "Every N weeks for weekly recurrence")
		nthWeekday := fs.Int("nth-weekday", 0, "Nth weekday (1..5 or -1 for last) for monthly_nth_weekday")
		dayOfMonth := fs.Int("day-of-month", 0, "Day of month (1..31) for monthly_day")
		startDate := fs.String("start-date", "", "Optional YYYY-MM-DD start bound")
		endDate := fs.String("end-date", "", "Optional YYYY-MM-DD end bound")
		_ = fs.Parse(args[1:])

		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		var scopes []playlist.PlaylistScope
		if *artistFolder != "" || *albumFolder != "" {
			scopes = append(scopes, playlist.PlaylistScope{
				ArtistFolder: *artistFolder,
				AlbumFolder:  *albumFolder,
			})
		}
		var schedules []playlist.ScheduleRule
		if *recurrence != "" || (*startLocal != "" && *endLocal != "") {
			rk := playlist.RecurrenceKind(*recurrence)
			if rk == "" {
				rk = playlist.RecurrenceWeekly
			}
			schedules = append(schedules, playlist.ScheduleRule{
				RecurrenceKind: rk,
				StartTimeLocal: *startLocal,
				EndTimeLocal:   *endLocal,
				DaysOfWeekMask: parseDaysMask(*daysStr),
				WeekInterval:   *weekInterval,
				NthWeekday:     *nthWeekday,
				DayOfMonth:     *dayOfMonth,
				StartDate:      *startDate,
				EndDate:        *endDate,
			})
		}

		pl, st, err := store.UpsertPlaylist(*slug, playlist.Playlist{
			Name:                   *name,
			IsEnabled:              true,
			PlayMode:               playlist.PlayMode(*mode),
			PureRandom:             *pureRandom,
			Priority:               *priority,
			Weight:                 *weight,
			InterAlbumPauseMs:      uint32(*pauseMs),
			AvoidSameTrackMinutes:  *avoidTrackMin,
			AvoidSameAlbumMinutes:  *avoidAlbumMin,
			AvoidSameArtistMinutes: *avoidArtistMin,
			AvoidSameComposer:      *avoidComposer,
			Scopes:                 scopes,
			Schedules:              schedules,
		})
		if err != nil {
			fatal(err)
		}
		if err := web.MaterializeStationArtifacts(store, *st, *runtimeDir); err != nil {
			fatal(err)
		}
		sockPath := filepath.Join(*runtimeDir, "stations", st.Slug, "engine.sock")
		snapPath := filepath.Join(*runtimeDir, "stations", st.Slug, "snapshot.json")
		_ = runner.PushSnapshotOverSocket(sockPath, snapPath)

		fmt.Printf("Saved playlist %q (#%d, mode=%s, priority=%d, weight=%d) on station %s.\n",
			pl.Name, pl.ID, pl.PlayMode, pl.Priority, pl.Weight, st.Slug)

	default:
		fmt.Println("Usage: shostakovich playlist <list|create> [flags]")
		os.Exit(1)
	}
}

func runQueueSubcommand(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: shostakovich queue <next|skip-track|skip-album> [flags]")
		os.Exit(1)
	}
	switch args[0] {
	case "next":
		fs := flag.NewFlagSet("queue next", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
		slug := fs.String("station", "", "Station slug")
		artist := fs.String("artist", "", "Artist folder to queue after current Broadcast Unit")
		album := fs.String("album", "", "Album folder to queue after current Broadcast Unit")
		track := fs.String("track", "", "Relative track path to queue after current Broadcast Unit")
		_ = fs.Parse(args[1:])

		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		unit, err := store.BuildManualUnit(*slug, *artist, *album, *track)
		if err != nil {
			fatal(err)
		}
		sockPath := filepath.Join(*runtimeDir, "stations", *slug, "engine.sock")
		if _, err := runner.CallEngineRPC(sockPath, "engine.queue_next", unit); err != nil {
			fatal(fmt.Errorf("push queue_next to live engine: %w", err))
		}
		fmt.Printf("Queued %s (%d tracks) to air right after the active Broadcast Unit completes.\n",
			unit.UnitID, len(unit.Tracks))

	case "skip-track":
		fs := flag.NewFlagSet("queue skip-track", flag.ExitOnError)
		runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
		slug := fs.String("station", "", "Station slug")
		_ = fs.Parse(args[1:])
		sockPath := filepath.Join(*runtimeDir, "stations", *slug, "engine.sock")
		if _, err := runner.CallEngineRPC(sockPath, "engine.skip_track", nil); err != nil {
			fatal(err)
		}
		fmt.Println("Skipped current track.")

	case "skip-album":
		fs := flag.NewFlagSet("queue skip-album", flag.ExitOnError)
		runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
		slug := fs.String("station", "", "Station slug")
		_ = fs.Parse(args[1:])
		sockPath := filepath.Join(*runtimeDir, "stations", *slug, "engine.sock")
		if _, err := runner.CallEngineRPC(sockPath, "engine.skip_unit", nil); err != nil {
			fatal(err)
		}
		fmt.Println("Interrupted active album unit and advanced to the next Broadcast Unit.")

	default:
		fmt.Println("Usage: shostakovich queue <next|skip-track|skip-album> [flags]")
		os.Exit(1)
	}
}

func parseDaysMask(s string) uint8 {
	if strings.TrimSpace(s) == "" {
		return 0x7F
	}
	var mask uint8
	for _, tok := range strings.Split(s, ",") {
		switch strings.ToLower(strings.TrimSpace(tok)) {
		case "sun", "sunday":
			mask |= 1 << 0
		case "mon", "monday":
			mask |= 1 << 1
		case "tue", "tues", "tuesday":
			mask |= 1 << 2
		case "wed", "wednesday":
			mask |= 1 << 3
		case "thu", "thur", "thurs", "thursday":
			mask |= 1 << 4
		case "fri", "friday":
			mask |= 1 << 5
		case "sat", "saturday":
			mask |= 1 << 6
		}
	}
	if mask == 0 {
		return 0x7F
	}
	return mask
}

func runDSPSubcommand(args []string) {
	fs := flag.NewFlagSet("dsp", flag.ExitOnError)
	dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
	runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
	slug := fs.String("station", "", "Station slug")
	preset := fs.String("preset", "classical", "Broadcast DSP preset (classical, general_radio, talk_podcast)")
	shareEnc := fs.Bool("share-encoders", false, "Share identical codec+bitrate encoders across outputs")
	recordDJ := fs.Bool("record-dj", false, "Record Live DJ broadcasts to MP3")
	crossfadeMs := fs.Uint("dj-crossfade-ms", 1200, "Equal-power Live DJ takeover/return crossfade in ms")
	_ = fs.Parse(args)

	store, err := state.Open(*dataDir, "localhost")
	if err != nil {
		fatal(err)
	}
	st, err := store.UpdateBroadcastSettings(*slug, *preset, *shareEnc, *recordDJ, uint32(*crossfadeMs))
	if err != nil {
		fatal(err)
	}
	if err := web.MaterializeAndPushStation(store, *st, *runtimeDir); err != nil {
		fatal(err)
	}
	fmt.Printf("Updated station %s DSP: preset=%s share_encoders=%v record_live_dj=%v dj_crossfade_ms=%d\n",
		st.Slug, st.DSPPreset, st.ShareEncoders, st.RecordLiveDJ, st.DJCrossfadeMs)
}

func runDJSubcommand(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: shostakovich dj <list|add> [flags]")
		os.Exit(1)
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("dj list", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		slug := fs.String("station", "", "Station slug")
		_ = fs.Parse(args[1:])
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		accts, err := store.ListDJAccountsRedacted(*slug)
		if err != nil {
			fatal(err)
		}
		for _, a := range accts {
			fmt.Printf("%-20s (%s)\n", a.Username, a.DisplayName)
		}

	case "add":
		fs := flag.NewFlagSet("dj add", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
		slug := fs.String("station", "", "Station slug")
		user := fs.String("username", "", "DJ streamer username")
		pass := fs.String("password", "", "DJ streamer password (min 8 chars)")
		name := fs.String("name", "", "DJ public display name")
		_ = fs.Parse(args[1:])
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		st, err := store.UpsertDJAccount(*slug, *user, *pass, *name)
		if err != nil {
			fatal(err)
		}
		if err := web.MaterializeAndPushStation(store, *st, *runtimeDir); err != nil {
			fatal(err)
		}
		fmt.Printf("Saved Live DJ account %q on station %s (loopback ingress port %d).\n",
			*user, st.Slug, st.DJLoopbackPort)

	default:
		fmt.Println("Usage: shostakovich dj <list|add> [flags]")
		os.Exit(1)
	}
}

func runLuaSubcommand(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: shostakovich lua <list|set> [flags]")
		os.Exit(1)
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("lua list", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		slug := fs.String("station", "", "Station slug")
		_ = fs.Parse(args[1:])
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		st, err := store.GetStation(*slug)
		if err != nil {
			fatal(err)
		}
		for _, h := range st.LuaHooks {
			fmt.Printf("%-15s enabled=%-5v bytes=%d\n", h.Slot, h.IsEnabled, len(h.ScriptSource))
		}

	case "set":
		fs := flag.NewFlagSet("lua set", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
		slug := fs.String("station", "", "Station slug")
		slot := fs.String("slot", "main", "Hook slot (top, pre_playlists, pre_live, pre_crossfade, main, bottom)")
		enabled := fs.Bool("enabled", true, "Enable or disable hook slot")
		scriptFile := fs.String("file", "", "Path to Lua 5.4 script file")
		inline := fs.String("code", "", "Inline Lua 5.4 script snippet")
		_ = fs.Parse(args[1:])

		code := *inline
		if *scriptFile != "" {
			raw, err := os.ReadFile(*scriptFile)
			if err != nil {
				fatal(err)
			}
			code = string(raw)
		}
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		st, err := store.UpsertLuaHook(*slug, *slot, *enabled, code)
		if err != nil {
			fatal(err)
		}
		if err := web.MaterializeAndPushStation(store, *st, *runtimeDir); err != nil {
			fatal(err)
		}
		fmt.Printf("Saved Lua 5.4 hook slot [%s] (enabled=%v) on station %s.\n", *slot, *enabled, st.Slug)

	default:
		fmt.Println("Usage: shostakovich lua <list|set> [flags]")
		os.Exit(1)
	}
}

func runCueSubcommand(args []string) {
	if len(args) == 0 || args[0] != "set" {
		fmt.Println("Usage: shostakovich cue set --station <slug> --track <rel_path> [--cue-in-sec 1.5] [--cue-out-sec 180.0] [--crossfade-ms 1500]")
		os.Exit(1)
	}
	fs := flag.NewFlagSet("cue set", flag.ExitOnError)
	dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
	runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
	slug := fs.String("station", "", "Station slug")
	trackRel := fs.String("track", "", "Relative track path (e.g. Queen/Innuendo/01 - Innuendo.flac)")
	cueInSec := fs.Float64("cue-in-sec", -1, "Sample-accurate cue-in in seconds")
	cueOutSec := fs.Float64("cue-out-sec", -1, "Sample-accurate cue-out in seconds")
	xfadeMs := fs.Int("crossfade-ms", -1, "Track-mode equal-power crossfade in ms (ignored inside Albums)")
	_ = fs.Parse(args[1:])

	var cueIn, cueOut *uint64
	var xfade *uint32
	if *cueInSec >= 0 {
		v := uint64(*cueInSec * 48000.0)
		cueIn = &v
	}
	if *cueOutSec > 0 {
		v := uint64(*cueOutSec * 48000.0)
		cueOut = &v
	}
	if *xfadeMs >= 0 {
		v := uint32(*xfadeMs)
		xfade = &v
	}

	store, err := state.Open(*dataDir, "localhost")
	if err != nil {
		fatal(err)
	}
	st, err := store.SetMediaCueOverlay(*slug, *trackRel, cueIn, cueOut, xfade)
	if err != nil {
		fatal(err)
	}
	if err := web.MaterializeAndPushStation(store, *st, *runtimeDir); err != nil {
		fatal(err)
	}
	fmt.Printf("Saved sample-accurate cues on %s (%s).\n", *trackRel, st.Slug)
}

func runPodcastSubcommand(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: shostakovich podcast <list|config|publish> [flags]")
		os.Exit(1)
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("podcast list", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		slug := fs.String("station", "", "Station slug")
		_ = fs.Parse(args[1:])
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		st, err := store.GetStation(*slug)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Podcast %q (enabled=%v) — http://%s/%s/podcast.xml (%d episodes)\n",
			st.PodcastConfig.Title, st.PodcastConfig.IsEnabled, store.PublicHost(), st.Slug, len(st.PodcastEpisodes))
		for _, ep := range st.PodcastEpisodes {
			fmt.Printf("  - %s (%s, %d bytes)\n", ep.Title, ep.AudioFilename, ep.FileSizeBytes)
		}

	case "config":
		fs := flag.NewFlagSet("podcast config", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
		slug := fs.String("station", "", "Station slug")
		title := fs.String("title", "", "Podcast title")
		desc := fs.String("description", "", "Podcast description")
		author := fs.String("author", "", "Podcast author")
		enabled := fs.Bool("enable", true, "Enable public RSS 2.0 feed")
		_ = fs.Parse(args[1:])
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		st, err := store.UpdatePodcastConfig(*slug, podcast.Config{
			IsEnabled:   *enabled,
			Title:       *title,
			Description: *desc,
			Author:      *author,
			Language:    "en",
			Category:    "Music",
		})
		if err != nil {
			fatal(err)
		}
		if err := web.MaterializeStationArtifacts(store, *st, *runtimeDir); err != nil {
			fatal(err)
		}
		fmt.Printf("Updated podcast RSS config on %s (enabled=%v).\n", st.Slug, st.PodcastConfig.IsEnabled)

	case "publish":
		fs := flag.NewFlagSet("podcast publish", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
		slug := fs.String("station", "", "Station slug")
		recording := fs.String("recording", "", "Recorded MP3 filename in station RecordingsDir or PodcastsDir")
		title := fs.String("title", "", "Episode title")
		desc := fs.String("description", "", "Episode description")
		_ = fs.Parse(args[1:])
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		ep, st, err := store.PublishRecordingToPodcast(*slug, *recording, *title, *desc)
		if err != nil {
			fatal(err)
		}
		if err := web.MaterializeStationArtifacts(store, *st, *runtimeDir); err != nil {
			fatal(err)
		}
		fmt.Printf("Published podcast episode %q -> http://%s/%s/podcast.xml\n",
			ep.Title, store.PublicHost(), st.Slug)

	default:
		fmt.Println("Usage: shostakovich podcast <list|config|publish> [flags]")
		os.Exit(1)
	}
}

func runUserSubcommand(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: shostakovich user <list|create|sftp> [flags]")
		os.Exit(1)
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("user list", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		_ = fs.Parse(args[1:])
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		for _, u := range store.ListUsers() {
			fmt.Printf("#%d %-28s admin=%-5v can_use_sftp=%-5v ssh_keys=%d (%s)\n",
				u.ID, u.Email, u.IsPlatformAdmin, u.CanUseSFTP, u.SSHKeyCount, u.DisplayName)
		}

	case "create":
		fs := flag.NewFlagSet("user create", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		email := fs.String("email", "", "User email")
		name := fs.String("name", "", "Display name")
		pass := fs.String("password", "", "Password (min 10 chars)")
		isAdmin := fs.Bool("admin", false, "Grant platform administrator role")
		allowSFTP := fs.Bool("allow-sftp", false, "Allow user to perform bulk file operations via SFTP")
		stationsCSV := fs.String("stations", "", "Comma-separated allowed station slugs for non-admin users")
		_ = fs.Parse(args[1:])

		var allowed []string
		for _, s := range strings.Split(*stationsCSV, ",") {
			if clean := strings.TrimSpace(s); clean != "" {
				allowed = append(allowed, clean)
			}
		}
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		u, err := store.CreateUser(*email, *name, *pass, *isAdmin, *allowSFTP, allowed)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Created user %s (#%d, can_use_sftp=%v).\n", u.Email, u.ID, u.CanUseSFTP)

	case "sftp":
		fs := flag.NewFlagSet("user sftp", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		email := fs.String("email", "", "User email")
		enable := fs.Bool("enable", false, "Enable SFTP bulk file operations for this user")
		disable := fs.Bool("disable", false, "Disable SFTP bulk file operations for this user")
		sshKey := fs.String("ssh-key", "", "Optional SSH public key line (ssh-ed25519 ...) to attach to user")
		_ = fs.Parse(args[1:])

		if *enable == *disable && *sshKey == "" {
			fatal(fmt.Errorf("specify --enable or --disable (and/or --ssh-key)"))
		}
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		targetToggle := *enable
		if !*enable && !*disable {
			for _, existing := range store.ListUsers() {
				if strings.EqualFold(existing.Email, *email) {
					targetToggle = existing.CanUseSFTP
				}
			}
		}
		u, err := store.SetUserSFTPAccess(*email, targetToggle, *sshKey)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Updated user %s: can_use_sftp=%v ssh_keys=%d\n", u.Email, u.CanUseSFTP, u.SSHKeyCount)

	default:
		fmt.Println("Usage: shostakovich user <list|create|sftp> [flags]")
		os.Exit(1)
	}
}

func runMetadataSubcommand(args []string) {
	if len(args) == 0 || args[0] == "list" || strings.HasPrefix(args[0], "-") {
		fs := flag.NewFlagSet("metadata list", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		if len(args) > 0 && args[0] == "list" {
			_ = fs.Parse(args[1:])
		} else {
			_ = fs.Parse(args)
		}
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		for _, svc := range store.ListMetadataServices() {
			fmt.Printf("%-14s enabled=%-5v has_key=%-5v endpoint=%s\n",
				svc.ServiceKey, svc.Enabled, svc.HasEncryptedAPIKey, svc.EndpointURL)
		}
		return
	}

	switch args[0] {
	case "enable", "disable":
		en := args[0] == "enable"
		fs := flag.NewFlagSet("metadata "+args[0], flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		svc := fs.String("service", "", "Service key (musicbrainz, gnudb, lastfm)")
		endpoint := fs.String("endpoint", "", "Optional endpoint URL override")
		ua := fs.String("user-agent", "", "Required contact User-Agent for musicbrainz")
		apiKey := fs.String("api-key", "", "Write-only API key for lastfm")
		_ = fs.Parse(args[1:])

		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		updated, err := store.UpdateMetadataService(*svc, en, *endpoint, *ua, *apiKey)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Updated metadata service %s: enabled=%v\n", updated.ServiceKey, updated.Enabled)
	default:
		fmt.Println("Usage: shostakovich metadata [list|enable|disable] [flags]")
		os.Exit(1)
	}
}

func runBackupSubcommand(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: shostakovich backup <create|verify> [flags]")
		os.Exit(1)
	}
	switch args[0] {
	case "create":
		fs := flag.NewFlagSet("backup create", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		out := fs.String("out", "shostakovich-backup.tar.gz", "Destination .tar.gz path")
		_ = fs.Parse(args[1:])
		sum, err := ops.CreatePlatformBackup(*dataDir, *out)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Backup written to %s (sha256=%s)\n", *out, sum)
	case "verify":
		fs := flag.NewFlagSet("backup verify", flag.ExitOnError)
		file := fs.String("file", "", "Backup .tar.gz path")
		_ = fs.Parse(args[1:])
		entries, err := ops.VerifyPlatformBackup(*file)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Backup archive valid (%d entries): %v\n", len(entries), entries)
	default:
		fmt.Println("Usage: shostakovich backup <create|verify> [flags]")
		os.Exit(1)
	}
}

func runStorageSubcommand(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: shostakovich storage <list|create|verify> [flags]")
		os.Exit(1)
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("storage list", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		_ = fs.Parse(args[1:])
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		for _, loc := range store.ListStorageLocations() {
			fmt.Printf("#%d %-20s purpose=%-10s backend=%-14s access=%-18s health=%-11s path=%s\n",
				loc.ID, loc.Name, loc.Purpose, loc.Backend, loc.Access, loc.Health, loc.LocalPath)
		}

	case "create":
		fs := flag.NewFlagSet("storage create", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		name := fs.String("name", "", "Unique storage location name (e.g. zfs-classical)")
		purpose := fs.String("purpose", "media", "Purpose (media, recordings, podcasts, backups)")
		backend := fs.String("backend", "off_jail_local", "Backend (in_jail, off_jail_local, sftp, webdav)")
		access := fs.String("access", "managed", "Access mode (managed, existing_readonly, existing_shared_rw)")
		localPath := fs.String("path", "", "Inside-jail/chroot path or local lookahead cache path")
		remoteURL := fs.String("remote", "", "Remote WebDAV URL or SFTP host (for sftp/webdav)")
		remotePort := fs.Int("port", 22, "Remote SFTP port")
		remoteUser := fs.String("user", "", "Remote SFTP/WebDAV username")
		remotePass := fs.String("password", "", "Remote SFTP/WebDAV password")
		remoteBase := fs.String("remote-path", "/", "Remote base folder")
		hostKey := fs.String("host-key", "", "Pinned SSH host key authorized_keys line (for sftp)")
		_ = fs.Parse(args[1:])

		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		var rem *storage.RemoteConfig
		if *backend == "sftp" || *backend == "webdav" {
			rem = &storage.RemoteConfig{
				EndpointOrHost:        *remoteURL,
				Port:                  *remotePort,
				Username:              *remoteUser,
				Password:              *remotePass,
				RemoteBasePath:        *remoteBase,
				HostKeyAuthorizedLine: *hostKey,
			}
		}
		loc, err := store.CreateStorageLocation(context.Background(), storage.StorageLocation{
			Name:      *name,
			Purpose:   storage.Purpose(*purpose),
			Backend:   storage.BackendKind(*backend),
			Access:    storage.AccessMode(*access),
			LocalPath: *localPath,
			Remote:    rem,
		})
		if err != nil {
			fatal(err)
		}
		fmt.Printf("Created and verified storage location %q (#%d, health=%s, sentinel=%s)\n",
			loc.Name, loc.ID, loc.Health, loc.SentinelUUID)

	case "verify":
		fs := flag.NewFlagSet("storage verify", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		_ = fs.Parse(args[1:])
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		for _, loc := range store.VerifyAllStorageLocations(context.Background()) {
			fmt.Printf("%-20s health=%-11s err=%s\n", loc.Name, loc.Health, loc.LastError)
		}

	default:
		fmt.Println("Usage: shostakovich storage <list|create|verify> [flags]")
		os.Exit(1)
	}
}

func runMountSubcommand(args []string) {
	if len(args) == 0 {
		fmt.Println("Usage: shostakovich mount <list|set> [flags]")
		os.Exit(1)
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("mount list", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		slug := fs.String("station", "", "Station slug")
		_ = fs.Parse(args[1:])
		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		st, err := store.GetStation(*slug)
		if err != nil {
			fatal(err)
		}
		for _, m := range st.Mounts {
			enc := m.MP3Encoder
			if enc == "" && m.Format == "mp3" {
				enc = "rusty_mp3"
			}
			fmt.Printf("%-16s format=%-10s mp3_encoder=%-10s bitrate=%3dk default=%v name=%q\n",
				m.MountPath, m.Format, enc, m.BitrateKbps, m.IsDefault, m.DisplayName)
		}

	case "set":
		fs := flag.NewFlagSet("mount set", flag.ExitOnError)
		dataDir := fs.String("data-dir", "/var/db/shostakovich", "Data directory")
		runtimeDir := fs.String("runtime-dir", "/var/run/shostakovich", "Runtime directory")
		slug := fs.String("station", "", "Station slug")
		mountPath := fs.String("path", "/radio.mp3", "Mount path (e.g. /radio.mp3 or /classical.mp3)")
		displayName := fs.String("name", "", "Display label")
		format := fs.String("format", "mp3", "Codec (mp3, ogg_vorbis, aac_lc)")
		mp3Encoder := fs.String("mp3-encoder", "", "MP3 encoder engine (mp3lame_rs or rusty_mp3)")
		bitrate := fs.Uint("bitrate", 192, "Bitrate in kbps")
		isDefault := fs.Bool("default", false, "Set as default station mount")
		isPublic := fs.Bool("public", false, "Publish in Icecast YP directory")
		_ = fs.Parse(args[1:])

		store, err := state.Open(*dataDir, "localhost")
		if err != nil {
			fatal(err)
		}
		st, err := store.UpsertMount(*slug, state.MountConfig{
			MountPath:    *mountPath,
			DisplayName:  *displayName,
			Format:       *format,
			MP3Encoder:   *mp3Encoder,
			BitrateKbps:  uint16(*bitrate),
			IsDefault:    *isDefault,
			IsPublic:     *isPublic,
			EnableAutoDJ: true,
		})
		if err != nil {
			fatal(err)
		}
		_ = web.MaterializeAndPushStation(store, *st, *runtimeDir)
		fmt.Printf("Saved mount %s on station %q (format=%s mp3_encoder=%s bitrate=%dk)\n",
			*mountPath, st.Slug, *format, *mp3Encoder, *bitrate)

	default:
		fmt.Println("Usage: shostakovich mount <list|set> [flags]")
		os.Exit(1)
	}
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "shostakovich error: %v\n", err)
	os.Exit(1)
}

func printUsage() {
	fmt.Println("Usage: shostakovich <command>")
	fmt.Println("")
	fmt.Println("Commands:")
	fmt.Println("  setup             Claim first platform owner (permanently disarms web setup)")
	fmt.Println("  station create    Create a station and render portless nginx + loopback Icecast configs")
	fmt.Println("  station list      List configured stations and their portless stream URLs")
	fmt.Println("  library scan      Inspect Storage -> Artist -> Album Folder -> Multi-Disc Tracks")
	fmt.Println("  library analyze   Measure ITU-R BS.1770-4 track & album LUFS, True Peak, and clipping")
	fmt.Println("  library quarantined List DRM-encrypted and digitally clipped / quarantined files")
	fmt.Println("  playlist list     List Broadcast-Unit playlists, modes, priorities, and schedules")
	fmt.Println("  playlist create   Create/update a Track/Album Shuffle playlist with scopes & recurrence")
	fmt.Println("  queue next        Queue an album or track after the active Broadcast Unit completes")
	fmt.Println("  queue skip-track  Skip current track (advances within active album)")
	fmt.Println("  queue skip-album  Explicitly interrupt active album and advance to next Broadcast Unit")
	fmt.Println("  dsp               Configure open broadcast DSP preset, encoder sharing, and DJ recording")
	fmt.Println("  mount list|set    Manage stream mounts and per-mount MP3 encoder (mp3lame_rs vs rusty_mp3)")
	fmt.Println("  dj list|add       Manage Live DJ streamer accounts (Icecast SOURCE / HTTP PUT)")
	fmt.Println("  lua list|set      Manage sandboxed Lua 5.4 hook slots (top..bottom)")
	fmt.Println("  cue set           Configure sample-accurate 48 kHz cue-in, cue-out, and crossfade")
	fmt.Println("  podcast           Manage station RSS 2.0 podcast feed & publish recorded broadcasts")
	fmt.Println("  user list|create|sftp Manage users and per-user SFTP file-operations toggle")
	fmt.Println("  storage list      List named Storage Locations and mount-sentinel health")
	fmt.Println("  storage create    Register and verify an in-jail, off-jail, SFTP, or WebDAV location")
	fmt.Println("  storage verify    Verify mount sentinels and remote reachability across all locations")
	fmt.Println("  metadata          List or enable/disable opt-in MusicBrainz, GnuDB, and Last.fm")
	fmt.Println("  backup            Create or verify a checksummed platform backup archive")
	fmt.Println("  import-dry-run    Dry-run station JSON migration & Liquidsoap->Lua cookbook")
	fmt.Println("  migrate           Apply embedded PostgreSQL schema migrations")
	fmt.Println("  qualify           Run end-to-end live multi-daemon & SFTP/WebDJ/Podcast qualification")
	fmt.Println("  storage-example   Print sample FreeBSD ZFS off-jail preparation commands")
	fmt.Println("  version           Print version information")
}
