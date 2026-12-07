PORTNAME=	shostakovich
DISTVERSIONPREFIX=	v
DISTVERSION=	0.1.0-alpha1
CATEGORIES=	audio www

MAINTAINER=	anne@skydancerfamily.net
COMMENT=	Native Rust, Go, and Lua internet radio broadcasting platform
WWW=		https://github.com/anne-skydancer/shostakovich

LICENSE=	GPLv3
LICENSE_FILE=	${WRKSRC}/LICENSE

BUILD_DEPENDS=	rustc:lang/rust
RUN_DEPENDS=	icecast:audio/icecast \
		nginx:www/nginx

USES=		go:1.24+,no_targets
CGO_ENABLED=	0

USE_GITHUB=	yes
GH_ACCOUNT=	anne-skydancer
GH_PROJECT=	shostakovich

UID_FILES=	${PORTSDIR}/UIDs ${.CURDIR}/../../UIDs
GID_FILES=	${PORTSDIR}/GIDs ${.CURDIR}/../../GIDs
USERS=		shostakovich
GROUPS=		shostakovich

USE_RC_SUBR=	shostakovich
SUB_LIST=	USERS=${USERS} \
		GROUPS=${GROUPS}

OPTIONS_DEFINE=		FFMPEG PGSQL
OPTIONS_DEFAULT=	FFMPEG PGSQL
FFMPEG_DESC=		FFmpeg support for AAC-LC, HLS MPEG-TS, and legacy audio ingest
PGSQL_DESC=		Local PostgreSQL server inside the same jail

FFMPEG_RUN_DEPENDS=	ffmpeg:multimedia/ffmpeg
PGSQL_USES=		pgsql
PGSQL_VARS=		WANT_PGSQL=server

CARGO_ENV=	CARGO_HOME=${WRKDIR}/cargo-home
GO_ENV+=	GOTOOLCHAIN=local \
		GOPROXY=off \
		GOFLAGS="-mod=readonly" \
		GOCACHE=${WRKDIR}/go-cache \
		GOPATH=${WRKDIR}/gopath

do-build:
	cd ${WRKSRC}/engine && ${SETENV} ${MAKE_ENV} ${CARGO_ENV} \
		cargo build --release --offline --locked --jobs ${MAKE_JOBS_NUMBER}
	${MKDIR} ${WRKDIR}/bin
	cd ${WRKSRC}/control && ${SETENV} ${MAKE_ENV} ${GO_ENV} GO111MODULE=on \
		${GO_CMD} build ${GO_BUILDFLAGS} -mod=readonly -o ${WRKDIR}/bin/shostakovich-control ./cmd/shostakovich-control
	cd ${WRKSRC}/control && ${SETENV} ${MAKE_ENV} ${GO_ENV} GO111MODULE=on \
		${GO_CMD} build ${GO_BUILDFLAGS} -mod=readonly -o ${WRKDIR}/bin/shostakovich-runner ./cmd/shostakovich-runner
	cd ${WRKSRC}/control && ${SETENV} ${MAKE_ENV} ${GO_ENV} GO111MODULE=on \
		${GO_CMD} build ${GO_BUILDFLAGS} -mod=readonly -o ${WRKDIR}/bin/shostakovich ./cmd/shostakovich

do-test:
	cd ${WRKSRC}/engine && ${SETENV} ${MAKE_ENV} ${CARGO_ENV} \
		cargo test --release --offline --locked --jobs ${MAKE_JOBS_NUMBER}
	cd ${WRKSRC}/control && ${SETENV} ${MAKE_ENV} ${GO_ENV} GO111MODULE=on \
		${GO_CMD} test ${GO_TESTFLAGS} -mod=readonly ./...

do-install:
	${INSTALL_PROGRAM} ${WRKSRC}/engine/target/release/shostakovich-engine \
		${STAGEDIR}${PREFIX}/bin/shostakovich-engine
	${INSTALL_PROGRAM} ${WRKDIR}/bin/shostakovich-control \
		${STAGEDIR}${PREFIX}/bin/shostakovich-control
	${INSTALL_PROGRAM} ${WRKDIR}/bin/shostakovich-runner \
		${STAGEDIR}${PREFIX}/bin/shostakovich-runner
	${INSTALL_PROGRAM} ${WRKDIR}/bin/shostakovich \
		${STAGEDIR}${PREFIX}/bin/shostakovich
	${MKDIR} ${STAGEDIR}${DATADIR}/migrations \
		${STAGEDIR}${DATADIR}/nginx \
		${STAGEDIR}/var/db/shostakovich
	${INSTALL_DATA} ${WRKSRC}/control/migrations/0001_initial_schema.sql \
		${STAGEDIR}${DATADIR}/migrations/0001_initial_schema.sql
	${INSTALL_DATA} ${WRKSRC}/packaging/nginx/station-vhost.conf.tmpl \
		${STAGEDIR}${DATADIR}/nginx/station-vhost.conf.tmpl
	${INSTALL_DATA} ${WRKSRC}/packaging/nginx/stream-dj-sni.conf.tmpl \
		${STAGEDIR}${DATADIR}/nginx/stream-dj-sni.conf.tmpl

.include <bsd.port.mk>
