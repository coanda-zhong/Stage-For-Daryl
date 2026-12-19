<p align="center">
  <img src="stage_mgr_go/resources/icon.png" width="128" height="128" alt="Stage For Daryl icon">
</p>

<h1 align="center">Stage For Daryl</h1>

<p align="center">
  macOS Stage Manager, on Windows (Daryl customized edition).
</p>

<p align="center">
  <a href="README.zh-CN.md">简体中文</a> · <strong>English</strong>
</p>

<p align="center">
  <a href="https://github.com/coanda-zhong/Stage-For-Daryl/releases"><img src="https://img.shields.io/github/v/release/coanda-zhong/Stage-For-Daryl" alt="Release"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/coanda-zhong/Stage-For-Daryl" alt="MIT License"></a>
  <img src="https://img.shields.io/badge/platform-Windows%2010%2F11-0078D4" alt="Windows 10/11">
</p>

https://github.com/user-attachments/assets/d7c72abf-a951-44b9-9254-7b855a17b556

<p align="center">
  <img src="docs/screenshot.png" width="100%" alt="One app in the middle of the screen, the rest tucked away on the left">
</p>

## What it does

Only the app you're using stays on the desktop. Everything else shrinks into cards along the left edge. Click a card to switch to it.

## Stage For Daryl Enhancements

- **macOS-style Blank Desktop Click Clear & Restore**: Click blank desktop space to tuck the current stage away; click again to restore the last stage (or previous stage if the last window was closed), with single-click / double-click trigger modes.
- **Universal Tray, Menu, Desktop & Floating Drawer Protection (Local + Remote Control)**: Detects tray overflow flyouts (`^`), context menus, dropdowns, clipboard drawers (`ClipboardWin`, `Win+V`), inline desktop file renaming, desktop icon deselection, and modal dialogs/capture modes so clicking outside only finishes/dismisses that action without toggling stage windows; works identically under remote-control software.
- **Native Taskbar Multi-Profile Browser Cards & Badged Icons**: Reads per-window `AppUserModelID`, `RelaunchIconResource`, and custom `WM_SETICON` badges so Chrome/Edge profiles, PWAs, and multi-account/fingerprint browsers get separate cards with their true badged icons and profile names; compact browser extension/OAuth popups (such as Bitwarden or MetaMask) float cleanly above the browser without evicting it from the stage.
- **Zero-Polling App Alert Badge Dot**: Listens to native Windows `HSHELL_FLASH` taskbar alerts (WeChat, DingTalk, Slack, etc.) and displays an enlarged, high-visibility coral-red dot on the app icon corner (pulses gently for 2.2s, then rests statically with 0% idle redraws; clears on switch; toggleable in Settings → Sidebar).
- **3-Tier Gap to Desktop & Dynamic Silhouette Hit-Testing**: Proportional `Compact` (62%) / `Balanced` (80%) / `Default` (100%) work-area reservation in Settings → Sidebar with automatic icon anti-clipping, synced top stage-window lineup, empty-strip hint, and bottom overview button width, click-through transparent overflow, and dynamic 3D-projected card hover bounds so adjacent desktop icons and maximized window corners are never blocked prematurely.
- **Resolution-Change Recentering, Stubborn Window Hiding & System Tray Wake**: Automatically re-parks hidden windows off-screen on display/resolution changes, pulls any clipped non-maximized window back near the monitor center with peer-aware clickable staggering (never stacking multi-window apps on top of each other), hides self-clamping windows (such as QQ Music) cleanly at the DWM compositor layer (`alpha=0` + click-through, eliminating border/shadow ghosts and idle journal writes), and supports waking parked apps cleanly when clicking/double-clicking their system tray icons without altering native tray gestures.
- **Keep File Explorer on Stage When Opening Files**: Keeps the active File Explorer window on stage alongside newly opened media/document apps (videos, images, editors, viewers) launched via double-click or Enter inside Explorer, so closing the preview returns naturally to the folder without losing context (configurable toggle under Stage settings).
- **Fixed-Mode Auto-Dodge & Floating-Mode Idle Auto-Hide**: Adds complementary toggles under Settings → Sidebar: in **Fixed** mode, *Auto-hide when covered* preserves the work-area reservation (never covering desktop icons) while sliding the sidebar out whenever a non-maximized window is dragged over it; in **Floating** mode, *Keep hidden when idle* tucks the sidebar away even on an empty desktop so left-column desktop icons stay unobstructed until the pointer touches the screen edge.
- **Universal Display/DPI Adaptation, Instant New-Window Fitting & Off-Thread Journal**: Monitors full per-display geometry and DPI scaling fingerprints (handling remote Super-Screen and DPI-only changes cleanly), auto-fits oversized windows into smaller work areas, pulls newly opened or unminimized overflowing windows onto screen within 70ms without needing a stage switch, prioritizes `WM_ENDSESSION` restoration (`0x3FF`) before apps save exit bounds, filters out DWM `"Ghost"` (`Not Responding`) duplicate cards, and coalesces parking-journal `fsync` writes off the UI main thread.
- **Lean Idle Memory Footprint**: Tightens flight bitmap budgets (`32 / 64 / 128 MB`), evicts idle full-resolution flight buffers after 25s (while preserving hover prefetch and full configured switch quality), uses 360px supersampled sidebar card thumbnails (`-68%` card pixel RAM), prunes stale icon caches, and sets `GOGC=50`.
- **Minimized Windows Kept in Strip & Silent Thumbnail Warmup**: Minimized windows stay listed in the sidebar and warm up real preview thumbnails off-screen with zero flash or focus steal.
- **Intuitive Flight Quality & On-Demand Preview**: Clear `640P` / `1080P` (default) / `Native` flight quality tiers with inline descriptions and aligned hover prefetch, plus `On demand` (0 idle polling) / `5s` / `2s` strip preview refresh modes.
- **450ms Delayed Close Button & Extra Controls**: Optional close button with a `450ms` continuous hover delay to prevent misclicks, optional return-to-previous-window on minimize/close, GPU/CPU renderer toggle, drift prevention, and isolated `%LOCALAPPDATA%\Stage For Daryl` storage.

## Features

- One stage and one strip per monitor: only the app you're using stays on the desktop.
- The rest are grouped by app into cards, on the left or the right edge.
- Click a card to switch; Alt+Tab and the taskbar work as usual.
- With inactive windows hidden, minimizing a window on the stage works as in Windows: it goes to the taskbar, and if no other window is left on the stage, the previous stage comes back. Turn on "Minimize sends the stage to the sidebar" to send the whole stage group to the strip instead, without the window first vanishing into the taskbar, and bring back the previous stage. Win+D and Win+M clear all managed stages into their strips; repeating Win+D keeps them tucked away until you select a card. Disabling inactive-window hiding restores the native shortcuts.
- Drag a card to the desktop, or Shift-click it, for two apps side by side.
- The card of the stage you just left gets a dashed outline in the accent color, so after a detour to another app you can see at a glance what you were in the middle of. It can be turned off in Settings → Strip.
- Cards that stay put: turn on "List every stage in the strip" (Settings → Strip, off by default) and the cards stop trading places as you switch. The app on the stage keeps its card in the strip, as a faint gray ghost with a green check on its corner, whose opacity and grayscale you can set, and moving the pointer onto it, or a click, shakes it to say that this is the one open; the app you leave goes back to its own slot rather than the one you clicked, and new apps join at the bottom. If that slot is out of sight, the strip scrolls to it.
- List of the stage's windows: when the stage holds more than one window, small live thumbnails of them are listed top to bottom at the top of the strip, numbered 1/N, the active one highlighted, each tile tinted with the main color its window shows (black, white and gray left out), so windows of one app, such as VS Code windows with different title bar colors, tell apart at a glance. Click one to bring it to the front, hover to close it, or right-click to send its app to the strip. It can be turned off in Settings → Strip.
- Overview of every window on a display: click one to switch, or hover it to close it. Win+Tab opens it on every display at once, as Task View does, and so does a button over the display's bottom-left corner. With the strip on the left, that button and the panel at the bottom of the strip join into one big rounded button, flush with the screen's left and bottom edges, that lights up as one. The panel is frosted glass: its opacity and how much it blurs what is behind it are in the settings.
- Drag a window to another monitor and it joins the stage there.
- Drag a card up or down to reorder the strip, or into another monitor's strip to move the app there without opening it.
- Fixed or floating strip, per monitor, with adjustable width, icons, spacing, card position and tilt; the cards can sit lower than the middle, nearer to hand.
- Right-click a card to switch to it, join the stage, split a group (the stage's own card too), or close its windows.
- Separate windows of the same app (Settings → Stage, off by default): every window gets a card and a stage of its own, so one click brings back just that window. Apps you list there, File Explorer by default, keep their windows on one card; a card's right-click menu adds or removes its app.
- Companions: tools you open beside an app (say, a commit dialog) join the stage instead of taking it. Pick them in Settings.
- Nothing gets lost: quitting, crashing or signing out puts every window back, and a taskbar thumbnail peek brings one home for a moment.
- Interface in Simplified Chinese, Traditional Chinese, English and Japanese.

## Install

Grab the installer or portable executable from [Releases](https://github.com/coanda-zhong/Stage-For-Daryl/releases/latest) and run it. No admin rights needed.

> [!NOTE]
> The installer isn't signed, so Windows may warn about an unknown publisher. Click "Run anyway".

Works on Windows 10 and 11 (64-bit).

## How to use

- **Switch apps**: click a card on the left, or use Alt+Tab and the taskbar as usual.
- **See every window**: Win+Tab, or the panel at the bottom of the strip. Click one to switch to it; hover it to close it.
- **See the stage's windows**: the numbered thumbnails at the top of the strip list every window on the stage. Click one to bring it forward, hover to close it, right-click to send its app to the strip.
- **Close an app from the strip**: hover a card and click the round × at its top right; a card of several apps closes all of their windows.
- **Two apps at once**: drag a card onto the desktop, or Shift-click it.
- **Settings**: left-click the tray icon. Choose whether the strip is Fixed (always takes its edge) or Floating (hides when covered, comes back when you push the mouse to that edge), put it on the left or the right of each display, turn a display's strip off, and adjust width, icon size, spacing, how far down the cards sit, tilt, flight speed and quality, language and launch at login. The pages are listed down the left of the window (General, Sidebar, Stage, All Windows, Exceptions, About); everything about the overview (Win+Tab, the panel at the bottom of the strip, the corner button, the highlight color) is under All Windows.
- **Split a group**: right-click its card.
- **Restart / Quit**: right-click the tray icon → Restart or Quit. Both put every window back first; Restart then starts Stage Manager again.
- **Updates**: Stage Manager checks GitHub for a new release every few hours, and Settings → About shows the local version next to the latest one, with a button to check again at once. When a newer one is out, a red dot appears on the tray icon and on Settings → About; click "Download" there, or the first item of the tray menu, to open the release page. Turn it off in Settings → About.

## Known issues

- Cards show a snapshot from the moment the window was tucked away; they don't update live.
- Some games and DRM-protected video can't be captured, so their card shows only the icon.
- Apps running as administrator may not be manageable.

## Build it yourself

Requires Go 1.27.3 or newer:

```powershell
git clone https://github.com/coanda-zhong/Stage-For-Daryl.git
cd Stage-For-Daryl\stage_mgr_go
go run .
```

See [stage_mgr_go/README.md](stage_mgr_go/README.md) for building and running it safely, and [docs/CODEMAP.md](docs/CODEMAP.md) for where each behavior lives. [Issues](https://github.com/coanda-zhong/Stage-For-Daryl/issues) and PRs welcome.

## Other

No data collection. The only network access is checking GitHub for new releases, which you can turn off. [MIT License](LICENSE).

## Acknowledgements

Customized from [e1roy/stage-manager-for-windows](https://github.com/e1roy/stage-manager-for-windows) and [renkai9418/stage-bar](https://github.com/renkai9418/stage-bar). Thanks to [@e1roy](https://github.com/e1roy) and [@renkai9418](https://github.com/renkai9418) for their open-source work.
