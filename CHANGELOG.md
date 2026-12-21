# Changelog

All notable changes are listed here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

### Added

- Usage data, off unless you turn it on: asked once on first run, with a row in the Y menu to change it. When on, it sends a random install ID, the app's name and version, the device model and Onion version, and which screens you open and for how long. The data passes through Cloudflare; the server keeps the country and not your address. The README's Privacy section says the same.
- An About screen (Options) with the release, device, Onion version and free memory.
- Back up with a passphrase: the codes sealed with a passphrase you type, restored on another device through Import codes.
- Options > Clock check, for a clock kept right another way.

### Changed

- A clock that was never set no longer stops MiniKey from opening: over Wi-Fi it is checked against an HTTPS server, at the server's time.
- The wrong-code record is kept beside the device key instead of on the card, where deleting it reset the waits.
- An export with a link MiniKey can't use is imported once; the link is kept in a .skipped file and the export erased.

### Security

- A restored backup keeps only accounts a setup link could make, and the clock check follows no redirect.

## [1.3.1] - 2026-12-07

### Fixed

- An HTTPS error caused by the device's clock being behind now says so, with the date the device thinks it is and how to set the clock (MiniDeck 1.3.3).

## [1.3.0] - 2026-11-28

### Added

- Options pins the selected account to the top of the list, in either sort order, and unpins it. The pin is kept in the vault, and importing the account again keeps it.
- A code's own screen shows where the account is in the list, such as "2 of 3", for going through them with UP and DOWN.

### Changed

- Mozilla's root certificates as of 23 November 2026, for the clock check (MiniDeck 1.3.2).

### Fixed

- Changing Sort accounts, renaming an account or importing more no longer moves the selection to another account, so Rename and Remove in Options still name the one chosen in the list.
- A name of only spaces is no longer accepted when renaming an account.
- The note under "Unlocking…" and "Saving…" wraps instead of running off both edges of the screen.
- An account without a service name no longer shows its name twice on its own screen and under Remove.
- The dots of the unlock code sit on the pixel grid.

## [1.2.0] - 2026-11-19

### Added

- Options renames the selected account; importing the same export again doesn't add it back under its old name.

### Fixed

- A notice, a confirmation or the keyboard left open past the auto-lock time now locks MiniKey when closed, instead of showing the codes. A new unlock code or a removal confirmed after such a wait isn't applied.
- A wrong unlock code is counted before the vault is checked, so switching off during the check doesn't escape the growing wait.
- The auto-lock can't be beaten from Options: a press after a wait longer than the auto-lock time locks MiniKey before it changes anything, and raising Auto-lock afterwards no longer gets past it. This covers Appearance and the notices opened from Options too.
- Buttons pressed during the "Try again in N s" wait are dropped instead of being typed into the next code.
- A vault that can't be read (a card error, not a wrong code) no longer counts as a wrong try.

## [1.1.1] - 2026-11-12

### Changed

- Reaches the WireGuard and NetBird networks MiniScale 1.2 can join, through its proxy (MiniDeck 1.1.0).

## [1.1.0] - 2026-11-12

### Added

- X searches the accounts by service or account name, and B lists them all again.
- L2 and R2 jump to the next or previous letter when the accounts are sorted by name, or to the top and the bottom.
- On a code's own screen, UP and DOWN go to the other accounts without going back to the list.

### Changed

- The list's footer shows X Search and L2/R2; SELECT still changes the look, and Options has its row.

## [1.0.2] - 2026-11-08

### Changed

- A failed save says to check that the card has free space.
- An import reports how many accounts it added, not codes.
- Grey and red small text is easier to read (MiniDeck 1.0.3).

## [1.0.1] - 2026-11-03

### Security

- Imports now skip symbolic links, so erasing an import can't overwrite the file a link points to.

## [1.0.0] - 2026-11-02

### Added

- The first release: `otpauth://` imports, a button unlock code with lockout, the device key, clock correction, and options for the auto-lock time, showing the next code and sorting accounts by name.

[Unreleased]: https://github.com/zakijss/MiniKey/compare/v1.3.1...HEAD
[1.3.1]: https://github.com/zakijss/MiniKey/compare/v1.3.0...v1.3.1
[1.3.0]: https://github.com/zakijss/MiniKey/compare/v1.2.0...v1.3.0
[1.2.0]: https://github.com/zakijss/MiniKey/compare/v1.1.1...v1.2.0
[1.1.1]: https://github.com/zakijss/MiniKey/compare/v1.1.0...v1.1.1
[1.1.0]: https://github.com/zakijss/MiniKey/compare/v1.0.2...v1.1.0
[1.0.2]: https://github.com/zakijss/MiniKey/compare/v1.0.1...v1.0.2
[1.0.1]: https://github.com/zakijss/MiniKey/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/zakijss/MiniKey/releases/tag/v1.0.0
