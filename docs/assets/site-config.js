// The only place to change when a companion app or a download becomes public.
//
// public: while an app is false, the site names it but links nowhere and says that it is
// not public yet. Set it to true once its repository below is public.
//
// downloads: files on GitHub Releases. A list that is empty shows nothing at all. Add an
// entry only when the file exists, for example:
//   desk: [{ system: "macOS", href: "https://github.com/agentram/ovpn-desktop-manager/releases/download/1.0.0/OVPN-Desk.dmg" }],
window.OVPN_SITE = {
  public: { desk: false, android: false, ios: false },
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
