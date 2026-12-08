// SPDX-License-Identifier: GPL-3.0-only

package qualify

import (
	"context"
	"testing"
)

func TestPhase6EndToEndMultiDaemonBurnIn(t *testing.T) {
	if _, err := ResolveEngineBinary(""); err != nil {
		t.Skipf("shostakovich-engine binary not built prior to go test (%v)", err)
	}

	rep, err := Run(context.Background(), Options{
		WorkDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Phase 6 live qualification failed: %v", err)
	}

	if !rep.ClaimDisarmedVerified {
		t.Fatal("expected ClaimDisarmedVerified=true")
	}
	if rep.SFTPUploadedTracks != 2 || rep.BS1770AnalyzedTracks != 2 {
		t.Fatalf("unexpected SFTP/BS.1770 counts: %+v", rep)
	}
	if rep.ClassicalMP3Bytes < 4096 || rep.GeneralMP3Bytes < 4096 || rep.OggVorbisBytes < 2048 {
		t.Fatalf("unexpected stream byte counts: %+v", rep)
	}
	if !rep.MidAlbumCrashResumed {
		t.Fatal("expected MidAlbumCrashResumed=true")
	}
	if rep.WebDJRecordedFile == "" || !rep.PodcastRSSVerified {
		t.Fatalf("expected WebDJ recording + RSS podcast verification: %+v", rep)
	}
	t.Logf("Phase 6 live stack qualified (real_icecast=%v real_nginx=%v steps=%v)",
		rep.UsedRealIcecast, rep.UsedRealNginx, rep.StepsCompleted)
}
