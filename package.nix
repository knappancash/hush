{
  lib,
  buildGoModule,
  pkg-config,
  makeWrapper,
  libGL,
  libxkbcommon,
  vulkan-headers,
  vulkan-loader,
  wayland,
  libx11,
  libxcb,
  libxcursor,
  libxfixes,
  age-plugin-yubikey,
  git,
  sops,
}:

buildGoModule {
  pname = "hush";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ./.;
    fileset = lib.fileset.unions [
      ./go.mod
      ./go.sum
      (lib.fileset.fileFilter (f: f.hasExt "go") ./.)
      ./rip.alfred.hush.desktop
      ./assets/icon.svg
    ];
  };

  vendorHash = "sha256-/vArkGqwV5FDpNhfMfSN4J3LzvgYm5hZ0ILm9oA15vQ=";

  nativeBuildInputs = [
    pkg-config
    makeWrapper
  ];
  buildInputs = [
    libGL
    libxkbcommon
    vulkan-headers
    wayland
    libx11
    libxcb
    libxcursor
    libxfixes
  ];

  nativeCheckInputs = [
    git
    sops
  ];
  preCheck = "export HOME=$TMPDIR";

  postInstall = ''
    install -Dm644 rip.alfred.hush.desktop -t $out/share/applications
    install -Dm644 assets/icon.svg $out/share/icons/hicolor/scalable/apps/rip.alfred.hush.svg
  '';

  # Gio loads Vulkan with dlopen. The tools go last on PATH, so the user's own win.
  postFixup = ''
    wrapProgram $out/bin/hush \
      --prefix LD_LIBRARY_PATH : ${lib.makeLibraryPath [ vulkan-loader ]} \
      --suffix PATH : ${
        lib.makeBinPath [
          age-plugin-yubikey
          git
          sops
        ]
      }
  '';

  meta = {
    description = "Desktop viewer for sops-encrypted secrets, unlocked with age keys or a YubiKey";
    homepage = "https://github.com/knappancash/hush";
    license = lib.licenses.agpl3Only;
    mainProgram = "hush";
    platforms = lib.platforms.linux;
  };
}
