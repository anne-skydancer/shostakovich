// SPDX-License-Identifier: GPL-3.0-only

export type PlayMode =
  | "track_shuffle"
  | "album_shuffle"
  | "track_sequential"
  | "album_sequential";

export type RecurrenceKind =
  | "daily"
  | "weekly"
  | "monthly_nth_weekday"
  | "monthly_day"
  | "once";

export interface PlaylistScope {
  storage_name?: string;
  artist_folder?: string;
  album_folder?: string;
  is_exclude?: boolean;
}

export interface ScheduleRule {
  recurrence_kind: RecurrenceKind;
  start_time_local: string;
  end_time_local: string;
  days_of_week_mask?: number;
  week_interval?: number;
  nth_weekday?: number;
  day_of_month?: number;
  start_date?: string;
  end_date?: string;
}

export interface Playlist {
  id: number;
  name: string;
  is_enabled: boolean;
  play_mode: PlayMode;
  priority: number;
  weight: number;
  is_jingle?: boolean;
  inter_album_pause_ms: number;
  allow_mid_album_intermissions: boolean;
  avoid_same_track_minutes: number;
  avoid_same_album_minutes: number;
  avoid_same_artist_minutes: number;
  avoid_same_composer: boolean;
  scopes?: PlaylistScope[];
  track_paths?: string[];
  schedules?: ScheduleRule[];
}

export interface MountConfig {
  mount_path: string;
  display_name: string;
  format: "mp3" | "ogg_vorbis" | "aac_lc";
  mp3_encoder?: "rusty_mp3" | "mp3lame_rs";
  bitrate_kbps: number;
  is_default: boolean;
  is_public: boolean;
  enable_autodj: boolean;
}

export interface HLSVariantConfig {
  name: string;
  bitrate_kbps: number;
}

export interface MediaFolderEntry {
  name: string;
  relative_path: string;
  subfolder_count: number;
  track_count: number;
}

export interface MediaFileEntry {
  file_name: string;
  relative_path: string;
  size_bytes: number;
  title: string;
  artist: string;
  composer: string;
  album: string;
  disc_number: number;
  track_number: number;
  track_lufs?: number;
  is_encrypted: boolean;
  is_clipped: boolean;
  clipped_play_count: number;
  cue_in_frames_48k?: number;
  cue_out_frames_48k?: number;
  crossfade_ms?: number;
}

export interface MediaDirectoryListing {
  current_dir: string;
  all_folders: string[];
  total_files: number;
  total_bytes: number;
  folders: MediaFolderEntry[];
  files: MediaFileEntry[];
}

export interface StationView {
  id: number;
  slug: string;
  name: string;
  description: string;
  genre: string;
  timezone: string;
  dsp_preset: "classical" | "general_radio" | "talk_podcast" | "custom";
  share_encoders: boolean;
  record_live_dj: boolean;
  dj_crossfade_ms: number;
  enable_hls: boolean;
  hls_segment_length_sec: number;
  hls_variants: HLSVariantConfig[];
  mounts: MountConfig[];
  playlists: Playlist[];
  stream_urls_http: string[];
  stream_urls_https: string[];
}

export interface PublicUser {
  id: number;
  email: string;
  display_name: string;
  is_platform_admin: boolean;
  is_disabled: boolean;
  can_use_sftp: boolean;
  ssh_key_count: number;
  allowed_station_slugs?: string[];
}

export interface StorageLocation {
  id: number;
  name: string;
  purpose: "media" | "recordings" | "podcasts" | "backups";
  backend_kind: "in_jail" | "off_jail_local" | "sftp" | "webdav";
  access_mode: "managed" | "existing_readonly" | "existing_shared_rw";
  local_path: string;
  mount_sentinel_uuid: string;
  health_state: "healthy" | "unavailable" | "degraded";
  last_error?: string;
}

export interface MetadataServiceConfig {
  service_key: "musicbrainz" | "gnudb" | "lastfm";
  enabled: boolean;
  endpoint_url: string;
  contact_user_agent?: string;
  has_encrypted_api_key: boolean;
}
