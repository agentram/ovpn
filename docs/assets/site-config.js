// The only place to change when the companion apps and the downloads become public.
//
// appsPublic: while it is false, the site names OVPN Desk and O Tunnel but links to
// neither. Set it to true once the repositories below are public: every "coming soon"
// note is replaced by its link or button, and the footer names one licence for all of
// them. Check that each repository carries it first.
//
// downloads: files on GitHub Releases. A list that is empty shows nothing at all. Add an
// entry only when the file exists, for example:
//   desk: [{ system: "macOS", href: "https://github.com/agentram/ovpn-desktop-manager/releases/download/1.0.0/OVPN-Desk.dmg" }],
window.OVPN_SITE = {
  appsPublic: false,
  links: {
    desk: "https://github.com/agentram/ovpn-desktop-manager",
    android: "https://github.com/agentram/ovpn-android-client",
    ios: "https://github.com/agentram/ovpn-ios-client",
  },
  downloads: {
    core: [],
    desk: [],
    android: [],
  },
};
