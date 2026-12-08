# SPDX-License-Identifier: GPL-3.0-only
Name:           shostakovich
Version:        0.1.0
Release:        1%{?dist}
Summary:        Native Rust, Go, and Lua 5.4 internet radio broadcasting platform
License:        GPL-3.0-only
URL:            https://github.com/anne-skydancer/shostakovich
Source0:        %{url}/archive/refs/tags/v0.1.0-r10.tar.gz

BuildRequires:  cargo
BuildRequires:  rust
BuildRequires:  golang >= 1.24
Requires:       icecast
Requires:       nginx
Requires:       postgresql-server
Requires:       ffmpeg-free

%description
Clean-room GPL-3.0 internet radio and personal/public audio broadcasting platform
built for hardened Linux chroots (s6, dinit, OpenRC, systemd) and FreeBSD VNET
jails without Docker.

%prep
%autosetup -n %{name}-0.1.0-r10

%build
cd engine && cargo build --release --offline --locked
cd ..
mkdir -p bin
cd control
export CGO_ENABLED=0
go build -mod=vendor -trimpath -o ../bin/shostakovich-control      ./cmd/shostakovich-control
go build -mod=vendor -trimpath -o ../bin/shostakovich-runner       ./cmd/shostakovich-runner
go build -mod=vendor -trimpath -o ../bin/shostakovich-nginx-reload ./cmd/shostakovich-nginx-reload
go build -mod=vendor -trimpath -o ../bin/shostakovich              ./cmd/shostakovich

%check
cd engine && cargo test --release --offline --locked
cd ../control && CGO_ENABLED=0 go test -mod=vendor ./...

%install
install -Dm0755 engine/target/release/shostakovich-engine %{buildroot}%{_bindir}/shostakovich-engine
install -Dm0755 bin/shostakovich-control                  %{buildroot}%{_bindir}/shostakovich-control
install -Dm0755 bin/shostakovich-runner                   %{buildroot}%{_bindir}/shostakovich-runner
install -Dm0755 bin/shostakovich-nginx-reload             %{buildroot}%{_bindir}/shostakovich-nginx-reload
install -Dm0755 bin/shostakovich                          %{buildroot}%{_bindir}/shostakovich
install -Dm0755 packaging/s6/shostakovich-control/run      %{buildroot}%{_datadir}/shostakovich/init/s6/shostakovich-control/run
install -Dm0755 packaging/s6/shostakovich-runner/run       %{buildroot}%{_datadir}/shostakovich/init/s6/shostakovich-runner/run
install -Dm0644 packaging/dinit/shostakovich-control       %{buildroot}%{_datadir}/shostakovich/init/dinit/shostakovich-control
install -Dm0644 packaging/dinit/shostakovich-runner        %{buildroot}%{_datadir}/shostakovich/init/dinit/shostakovich-runner
install -Dm0755 packaging/openrc/shostakovich-control.initd %{buildroot}%{_datadir}/shostakovich/init/openrc/shostakovich-control
install -Dm0755 packaging/openrc/shostakovich-runner.initd  %{buildroot}%{_datadir}/shostakovich/init/openrc/shostakovich-runner
install -Dm0755 packaging/chroot/linux-chroot-bootstrap.sh %{buildroot}%{_datadir}/shostakovich/chroot/linux-chroot-bootstrap.sh
install -Dm0644 packaging/systemd/shostakovich-control.service %{buildroot}/usr/lib/systemd/system/shostakovich-control.service
install -Dm0644 packaging/systemd/shostakovich-runner.service  %{buildroot}/usr/lib/systemd/system/shostakovich-runner.service

%files
%license LICENSE
%{_bindir}/shostakovich*
%{_datadir}/shostakovich/init/*
%{_datadir}/shostakovich/chroot/*
/usr/lib/systemd/system/shostakovich-*.service
