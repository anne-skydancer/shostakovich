PORTNAME=	shostakovich
DISTVERSION=	0.1.0
CATEGORIES=	audio www

MAINTAINER=	anne@skydancerfamily.net
COMMENT=	Native Rust, Go, and Lua internet radio broadcasting platform
WWW=		https://github.com/anne-skydancer/shostakovich

LICENSE=	GPLv3
LICENSE_FILE=	${WRKSRC}/LICENSE

BUILD_DEPENDS=	icecast:audio/icecast \
		nginx:www/nginx
RUN_DEPENDS=	icecast:audio/icecast \
		nginx:www/nginx

USES=		cargo go:1.26+,no_targets
CARGO_SRC_SUBDIR=	engine
CARGO_BUILD=	no
CARGO_INSTALL=	no
CARGO_TEST=	no
CGO_ENABLED=	0

USE_GITHUB=	yes
GH_ACCOUNT=	anne-skydancer
GH_PROJECT=	shostakovich
GH_TAGNAME=	v0.1.0-r13

UID_FILES=	${PORTSDIR}/UIDs ${.CURDIR}/../../UIDs
GID_FILES=	${PORTSDIR}/GIDs ${.CURDIR}/../../GIDs
USERS=		shostakovich
GROUPS=		shostakovich

USE_RC_SUBR=	shostakovich
SUB_LIST=	USERS=${USERS} \
		GROUPS=${GROUPS}

OPTIONS_DEFINE=		FFMPEG PGSQL
OPTIONS_DEFAULT=	FFMPEG
FFMPEG_DESC=		FFmpeg support for AAC-LC, HLS MPEG-TS, and legacy audio ingest
PGSQL_DESC=		Local PostgreSQL server (optional mirror of the state file)

FFMPEG_RUN_DEPENDS=	ffmpeg:multimedia/ffmpeg
PGSQL_USES=		pgsql
PGSQL_VARS=		WANT_PGSQL=server

GO_ENV+=	GOTOOLCHAIN=local \
		GOPROXY=off \
		GOFLAGS="-mod=vendor" \
		GOCACHE=${WRKDIR}/go-cache \
		GOPATH=${WRKDIR}/gopath

do-build:
	@${CARGO_CARGO_RUN} build \
		--manifest-path ${CARGO_CARGOTOML} \
		--offline \
		${CARGO_BUILD_ARGS}
	${MKDIR} ${WRKDIR}/bin
	cd ${WRKSRC}/control && ${SETENV} ${MAKE_ENV} ${GO_ENV} GO111MODULE=on \
		${GO_CMD} build ${GO_BUILDFLAGS} -mod=vendor -o ${WRKDIR}/bin/shostakovich-control ./cmd/shostakovich-control
	cd ${WRKSRC}/control && ${SETENV} ${MAKE_ENV} ${GO_ENV} GO111MODULE=on \
		${GO_CMD} build ${GO_BUILDFLAGS} -mod=vendor -o ${WRKDIR}/bin/shostakovich-runner ./cmd/shostakovich-runner
	cd ${WRKSRC}/control && ${SETENV} ${MAKE_ENV} ${GO_ENV} GO111MODULE=on \
		${GO_CMD} build ${GO_BUILDFLAGS} -mod=vendor -o ${WRKDIR}/bin/shostakovich-nginx-reload ./cmd/shostakovich-nginx-reload
	cd ${WRKSRC}/control && ${SETENV} ${MAKE_ENV} ${GO_ENV} GO111MODULE=on \
		${GO_CMD} build ${GO_BUILDFLAGS} -mod=vendor -o ${WRKDIR}/bin/shostakovich ./cmd/shostakovich

post-build: do-test

do-test:
	@${CARGO_CARGO_RUN} test \
		--manifest-path ${CARGO_CARGOTOML} \
		--offline \
		${CARGO_TEST_ARGS}
	cd ${WRKSRC}/control && ${SETENV} ${MAKE_ENV} ${GO_ENV} GO111MODULE=on \
		SHOSTAKOVICH_ENGINE_BIN=${CARGO_TARGET_DIR}/release/shostakovich-engine \
		${GO_CMD} test -v ${GO_TESTFLAGS} -mod=vendor ./...

do-install:
	${INSTALL_PROGRAM} ${CARGO_TARGET_DIR}/release/shostakovich-engine \
		${STAGEDIR}${PREFIX}/bin/shostakovich-engine
	${INSTALL_PROGRAM} ${WRKDIR}/bin/shostakovich-control \
		${STAGEDIR}${PREFIX}/bin/shostakovich-control
	${INSTALL_PROGRAM} ${WRKDIR}/bin/shostakovich-runner \
		${STAGEDIR}${PREFIX}/bin/shostakovich-runner
	${INSTALL_PROGRAM} ${WRKDIR}/bin/shostakovich-nginx-reload \
		${STAGEDIR}${PREFIX}/bin/shostakovich-nginx-reload
	${INSTALL_PROGRAM} ${WRKDIR}/bin/shostakovich \
		${STAGEDIR}${PREFIX}/bin/shostakovich
	${MKDIR} ${STAGEDIR}${DATADIR}/migrations \
		${STAGEDIR}${DATADIR}/nginx \
		${STAGEDIR}${DATADIR}/freebsd \
		${STAGEDIR}/var/db/shostakovich
	${INSTALL_DATA} ${WRKSRC}/control/migrations/0001_initial_schema.sql \
		${STAGEDIR}${DATADIR}/migrations/0001_initial_schema.sql
	${INSTALL_DATA} ${WRKSRC}/control/migrations/0002_broadcast_unit_playlists.sql \
		${STAGEDIR}${DATADIR}/migrations/0002_broadcast_unit_playlists.sql
	${INSTALL_DATA} ${WRKSRC}/control/migrations/0003_unified_sftp_rbac_and_ops.sql \
		${STAGEDIR}${DATADIR}/migrations/0003_unified_sftp_rbac_and_ops.sql
	${INSTALL_DATA} ${WRKSRC}/control/migrations/0004_pure_random_cues_podcasts_webdj.sql \
		${STAGEDIR}${DATADIR}/migrations/0004_pure_random_cues_podcasts_webdj.sql
	${INSTALL_DATA} ${WRKSRC}/control/migrations/0005_mp3_encoder_choice.sql \
		${STAGEDIR}${DATADIR}/migrations/0005_mp3_encoder_choice.sql
	${INSTALL_DATA} ${WRKSRC}/control/migrations/0006_media_library_and_curated_playlists.sql \
		${STAGEDIR}${DATADIR}/migrations/0006_media_library_and_curated_playlists.sql
	${INSTALL_SCRIPT} ${WRKSRC}/packaging/freebsd/vnet-jail-bootstrap.sh \
		${STAGEDIR}${DATADIR}/freebsd/vnet-jail-bootstrap.sh
	${INSTALL_DATA} ${WRKSRC}/packaging/nginx/station-vhost.conf.tmpl \
		${STAGEDIR}${DATADIR}/nginx/station-vhost.conf.tmpl
	${INSTALL_DATA} ${WRKSRC}/packaging/nginx/stream-dj-sni.conf.tmpl \
		${STAGEDIR}${DATADIR}/nginx/stream-dj-sni.conf.tmpl

.include <bsd.port.mk>
