{
  description = "Personal CLI and Waybar climate monitor for Dadjet CO2 and Xiaomi LYWSD03MMC sensors";

  inputs = {
    nixpkgs.url = "github:nixos/nixpkgs/nixos-unstable";
  };

  outputs = { self, nixpkgs }:
    let
      supportedSystems = [ "x86_64-linux" "aarch64-linux" ];
      forAllSystems = nixpkgs.lib.genAttrs supportedSystems;
    in
    {
      packages = forAllSystems (system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
          buildGoModule = pkgs.buildGoModule.override { go = pkgs.go_1_27; };
        in
        rec {
          waybar-climate = buildGoModule {
            pname = "waybar-climate";
            version = "0.0.1";

            src = ./.;
            subPackages = [ "." ];
            vendorHash = "sha256-y+3dL8WEiN4PDHLX9/iNijS20wUheiJ+mZrM7af69G0=";

            ldflags = [ "-s" "-w" ];

            meta = with pkgs.lib; {
              description = "Personal CLI and Waybar climate monitor for Dadjet CO2 and Xiaomi LYWSD03MMC sensors";
              homepage = "https://github.com/fosiodev/waybar-climate";
              license = licenses.mit;
              mainProgram = "waybar-climate";
              platforms = platforms.linux;
            };
          };

          default = waybar-climate;
        }
      );

      devShells = forAllSystems (system:
        let
          pkgs = nixpkgs.legacyPackages.${system};
        in
        {
          default = pkgs.mkShell {
            packages = with pkgs; [
              go_1_27
              gopls
              gotools
              golangci-lint
              git
            ];

            shellHook = ''
              echo "waybar-climate development shell"
              go version
            '';
          };
        }
      );

      nixosModules.default = { config, lib, pkgs, ... }:
        let
          cfg = config.hardware.waybar-climate;
        in
        {
          options.hardware.waybar-climate = {
            enable = lib.mkEnableOption "waybar-climate monitor (package + Dadjet udev rules)";

            package = lib.mkOption {
              type = lib.types.package;
              default = self.packages.${pkgs.stdenv.hostPlatform.system}.default;
              description = "The waybar-climate package to install.";
            };
          };

          config = lib.mkIf cfg.enable {
            environment.systemPackages = [ cfg.package ];

            services.udev.extraRules = ''
              KERNEL=="hidraw*", ATTRS{idVendor}=="04d9", ATTRS{idProduct}=="a052", MODE="0660", GROUP="input", TAG+="uaccess"
            '';
          };
        };

      nixosModules.waybar-climate = self.nixosModules.default;
    };
}
