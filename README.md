# waybar-climate

Personal Linux CLI and Waybar monitor for reading room air metrics from two specific sensors:

- **Dadjet MT8057 / ZyAura ZGm053U** (`04d9:a052`) via USB `/dev/hidraw*` (CO2 + fallback temperature)
- **Xiaomi Mijia LYWSD03MMC** flashed with [pvvx/ATC_MiThermometer](https://github.com/pvvx/ATC_MiThermometer) broadcasting unencrypted **BTHome v2** advertisements via BlueZ D-Bus (temperature + humidity + battery)

> **Disclaimer:** This project was built with AI assistance as a personal script tailored strictly to my own two sensors and setup. Provided as-is — use at your own risk.

## Features

- Terminal mode with in-place single-line updates (`\r\033[K`).
- Automatic fallback to the CO2 sensor's built-in temperature if the BLE hygrometer goes offline or times out.
- Pure Go USB `hidraw` implementation (no `hidapi`/CGO required); uses BlueZ over D-Bus (`godbus/dbus/v5`) for passive BLE scanning.
- Two Waybar JSON modes with Pango markup colors:
  - `--waybar` — inline CO2, temperature, and humidity values in the bar.
  - `--waybar-icon` — compact single icon colored by the worst active threshold (`normal` / `warning` / `critical`) with a detailed per-sensor hover tooltip (including Xiaomi battery level).

## Requirements

- Linux with `/dev/hidraw*` support and read/write permissions for `04d9:a052`.
- Working Bluetooth adapter managed by BlueZ (`bluetoothd`) for the Xiaomi sensor (optional if you only use the CO2 sensor).
- Xiaomi LYWSD03MMC configured to broadcast unencrypted **BTHome v2**.
- Go 1.27+ to build from source.

## udev rules

To access the Dadjet CO2 monitor without root, install the provided udev rule (e.g. `udev/70-dadjet-co2.rules`):

```udev
KERNEL=="hidraw*", ATTRS{idVendor}=="04d9", ATTRS{idProduct}=="a052", MODE="0660", GROUP="input", TAG+="uaccess"
```

```bash
sudo cp ./udev/70-dadjet-co2.rules /etc/udev/rules.d/
sudo udevadm control --reload-rules
sudo udevadm trigger
```

Then unplug and replug the USB cable.

The NixOS module below installs this rule automatically.

## Installation

### NixOS / Nix flakes

Add the flake as an input in your system `flake.nix`:

```nix
waybar-climate = {
  url = "github:fosiodev/waybar-climate";
  inputs.nixpkgs.follows = "nixpkgs";
};
```

> The flake builds with `go_1_27`. If your system nixpkgs does not provide it,
> omit `inputs.nixpkgs.follows` so the flake uses its pinned nixpkgs.

#### NixOS module (recommended)

The module installs the package and the udev rule when enabled:

```nix
{
  imports = [ inputs.waybar-climate.nixosModules.default ];

  hardware.waybar-climate.enable = true;
}
```

You can override the package if needed:

```nix
hardware.waybar-climate.package = inputs.waybar-climate.packages.${pkgs.stdenv.hostPlatform.system}.default;
```

Make sure Bluetooth is enabled if you use the Xiaomi sensor:

```nix
hardware.bluetooth.enable = true;
```

Then apply the system configuration:

```bash
sudo nixos-rebuild switch
```

#### Package only

```nix
environment.systemPackages = [
  inputs.waybar-climate.packages.${pkgs.stdenv.hostPlatform.system}.default
];
```

If you install only the package, add the udev rule from
[`udev/70-dadjet-co2.rules`](udev/70-dadjet-co2.rules) manually and replug the sensor.

### Manual build

Requirements: Go 1.27+ and Linux.

```bash
git clone https://github.com/fosiodev/waybar-climate.git
cd waybar-climate
go build -o waybar-climate .
sudo install -Dm755 waybar-climate /usr/local/bin/waybar-climate
```

Then install the udev rule from [`udev/70-dadjet-co2.rules`](udev/70-dadjet-co2.rules)
and replug the USB sensor.

## Usage

Save your Xiaomi sensor's MAC address to `~/.config/waybar-climate-mac` (or `$XDG_CONFIG_HOME/waybar-climate-mac`):

```bash
echo "A4:C1:38:XX:XX:XX" > ~/.config/waybar-climate-mac
```

### Terminal

```bash
waybar-climate
```

You can also pass `--mac` explicitly to override the config file:

```bash
waybar-climate --mac A4:C1:38:XX:XX:XX
```

Add `--debug` to print BlueZ discovery events, raw BTHome frames, and stale-reset logs to `stderr`.

### Waybar

Inline mode:
```jsonc
"custom/waybar-climate": {
  "exec": "waybar-climate --waybar --warn-color '#e0af68' --crit-color '#f7768e'",
  "return-type": "json",
  "restart-interval": 5,
  "tooltip": false
}
```

Compact icon mode with hover tooltip:
```jsonc
"custom/waybar-climate": {
  "exec": "waybar-climate --waybar-icon --warn-color '#e0af68' --crit-color '#f7768e'",
  "return-type": "json",
  "restart-interval": 5,
  "tooltip": true
}
```

Available flags:
- `--waybar` — stream Waybar JSON lines with inline metrics instead of terminal output
- `--waybar-icon` — stream compact Waybar icon colored by worst severity with a detailed per-sensor tooltip
- `--icon` — icon used in `--waybar-icon` mode (default `󰽔`)
- `--mac` — Xiaomi LYWSD03MMC MAC address (defaults to reading `~/.config/waybar-climate-mac`)
- `--co2-warn` / `--co2-crit` — CO2 ppm thresholds (default `800` / `1200`)
- `--hum-low` — low humidity % threshold (default `40`)
- `--bat-warn` / `--bat-crit` — Xiaomi battery % thresholds (default `20` / `10`)
- `--warn-color` / `--crit-color` — Pango hex colors (default `#e0af68` / `#f7768e`)
- `--co2-timeout` / `--ble-timeout` — reset values to `--` if no packets arrive (default `30s` / `45s`)
- `--debug` — log BLE/timeout diagnostics to `stderr`
