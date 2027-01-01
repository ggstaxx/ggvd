{
  description = "ggvd: screen capture and real-time video coding for ggui, without cgo";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  outputs =
    { self, nixpkgs }:
    let
      inherit (nixpkgs) lib;

      forAllSystems =
        f:
        lib.genAttrs [
          "x86_64-linux"
          "aarch64-linux"
          "aarch64-darwin"
        ] (system: f nixpkgs.legacyPackages.${system});

      # What ggvd opens at run time through purego, by name: the software
      # codec everywhere, and VA-API, PipeWire and GBM on Linux. Nix has no
      # global library path for those names to resolve in.
      codecLibraries =
        pkgs:
        [
          pkgs.openh264
          pkgs.libvpx
        ]
        ++ lib.optionals pkgs.stdenv.hostPlatform.isLinux [
          pkgs.libva
          pkgs.pipewire
          pkgs.libgbm
        ];

      # What a ggui window opens the same way, as ggui's flake lists them.
      windowLibraries =
        pkgs:
        lib.optionals pkgs.stdenv.hostPlatform.isLinux (
          with pkgs;
          [
            libGL
            vulkan-loader
            wayland
            libxkbcommon
            libx11
            libxcursor
            libxext
            libxi
            libxinerama
            libxrandr
            libxrender
          ]
        );

      runtimeLibraries = pkgs: codecLibraries pkgs ++ windowLibraries pkgs;

      # The OpenH264 library, for openh264.EncoderOptions.Library.
      openh264Library =
        pkgs: "${pkgs.openh264}/lib/libopenh264${pkgs.stdenv.hostPlatform.extensions.sharedLibrary}";

      # The module, built and tested whole.
      ggvd =
        pkgs:
        # The Go that go.mod names.
        pkgs.buildGo127Module {
          pname = "ggvd";
          version = "0-unstable-${
            lib.concatStringsSep "-" [
              (lib.substring 0 4 self.lastModifiedDate)
              (lib.substring 4 2 self.lastModifiedDate)
              (lib.substring 6 2 self.lastModifiedDate)
            ]
          }";

          src = lib.fileset.toSource {
            root = ./.;
            fileset = lib.fileset.unions [
              ./go.mod
              ./go.sum
              (lib.fileset.fileFilter (file: file.hasExt "go") ./.)
              # The streams the tests of the H.264 parser read.
              ./internal/avc/testdata
              # And the files the tests of demux and vpx read.
              ./demux/testdata
            ];
          };

          vendorHash = "sha256-Za2v55RYdEa93I6hnmvBjkbBqKlxVw/2S08KhOEL09U=";

          # Every package, with the viewer example, which buildGoModule
          # leaves out of its own list.
          subPackages = [
            "."
            "auto"
            "ggvdtest"
            "h264"
            "openh264"
            "portal"
            "sckit"
            "videotoolbox"
            "wgc"
            "vaapi"
            "videoview"
            "wlcapture"
            "internal/avc"
            "internal/cmd/bench"
            "internal/cmd/benchdec"
            "examples/viewer"
          ];

          env.CGO_ENABLED = 0;

          # The tests of the software codec run on this library. Those
          # that need a GPU or a compositor skip themselves in the build
          # sandbox, which has neither.
          env.GGVD_OPENH264_LIBRARY = openh264Library pkgs;

          nativeBuildInputs = lib.optionals pkgs.stdenv.hostPlatform.isLinux [ pkgs.makeWrapper ];

          # The tests of the portal run a session bus of their own, with
          # a fake portal on it, and load PipeWire's library.
          nativeCheckInputs = lib.optionals pkgs.stdenv.hostPlatform.isLinux [ pkgs.dbus ];
          preCheck = lib.optionalString pkgs.stdenv.hostPlatform.isLinux ''
            export LD_LIBRARY_PATH=${lib.makeLibraryPath [ pkgs.pipewire ]}
          '';

          # The library itself has no program: what it installs is the
          # viewer example, which needs the libraries above.
          postInstall = ''
            rm $out/bin/bench
          ''
          + lib.optionalString pkgs.stdenv.hostPlatform.isLinux ''
            wrapProgram $out/bin/viewer \
              --prefix LD_LIBRARY_PATH : ${lib.makeLibraryPath (runtimeLibraries pkgs)}
          '';

          meta = {
            description = "Screen capture and real-time video coding for ggui apps";
            homepage = "https://github.com/ggstaxx/ggvd";
            license = lib.licenses.mit;
            mainProgram = "viewer";
            platforms = lib.platforms.linux ++ lib.platforms.darwin;
          };
        };
    in
    {
      packages = forAllSystems (pkgs: {
        default = ggvd pkgs;
      });

      # `nix flake check` builds the module and runs its tests.
      checks = forAllSystems (pkgs: {
        default = ggvd pkgs;
      });

      devShells = forAllSystems (
        pkgs:
        let
          shell =
            env:
            pkgs.mkShell (
              {
                packages =
                  with pkgs;
                  [
                    # The version go.mod names.
                    go_1_27
                    gopls
                    # staticcheck.
                    go-tools
                    # What the encoders are measured against, and what
                    # reads their streams back.
                    ffmpeg
                  ]
                  # vainfo, which lists what a GPU encodes and decodes.
                  # And dbus-daemon, for the tests that run a bus of
                  # their own.
                  ++ lib.optionals pkgs.stdenv.hostPlatform.isLinux [
                    pkgs.libva-utils
                    pkgs.dbus
                  ];

                # The binaries go builds have no run path, so the shell
                # lends them the libraries.
                LD_LIBRARY_PATH = lib.makeLibraryPath (runtimeLibraries pkgs);
                GGVD_OPENH264_LIBRARY = openh264Library pkgs;
              }
              # The real portal, which a test of package portal runs on a
              # bus of its own when GGVD_TEST_HYPRLAND=1 is set in a
              # Hyprland session.
              // lib.optionalAttrs pkgs.stdenv.hostPlatform.isLinux {
                GGVD_TEST_PORTAL_FRONTEND = "${pkgs.xdg-desktop-portal}/libexec";
                GGVD_TEST_PORTAL_HYPRLAND = "${pkgs.xdg-desktop-portal-hyprland}";
              }
              // env
            );
        in
        {
          default = shell { };
        }
        // lib.optionalAttrs pkgs.stdenv.hostPlatform.isx86_64 {
          # `nix develop .#intel`: VA-API finds Intel's driver, on a
          # system that has none installed. The system's own drivers are
          # no longer looked for.
          intel = shell { LIBVA_DRIVERS_PATH = "${pkgs.intel-media-driver}/lib/dri"; };
        }
      );

      formatter = forAllSystems (pkgs: pkgs.nixfmt);
    };
}
