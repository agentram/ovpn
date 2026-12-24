// The only place to change when a companion app or a download becomes public.
//
// public: while an app is false, the site shows it without a link to its repository.
// Set it to true once the repository below is public.
//
// downloads: files on GitHub Releases. A list that is empty shows nothing at all. Add an
// entry only when the file exists. File names without a version keep working after a release.
window.OVPN_SITE = {
  public: { desk: true, android: true, ios: false },
  links: {
    desk: "https://github.com/agentram/ovpn-desktop-manager",
    android: "https://github.com/agentram/ovpn-android-client",
    ios: "https://github.com/agentram/ovpn-ios-client",
  },
  downloads: {
    core: [
      { system: "macOS ARM", href: "https://github.com/agentram/ovpn/releases/latest/download/ovpn-macos-arm64.tar.gz" },
      { system: "macOS Intel", href: "https://github.com/agentram/ovpn/releases/latest/download/ovpn-macos-amd64.tar.gz" },
      { system: "Linux x86-64", href: "https://github.com/agentram/ovpn/releases/latest/download/ovpn-linux-amd64.tar.gz" },
      { system: "Linux ARM64", href: "https://github.com/agentram/ovpn/releases/latest/download/ovpn-linux-arm64.tar.gz" },
      { system: "Windows x86-64", href: "https://github.com/agentram/ovpn/releases/latest/download/ovpn-windows-amd64.zip" },
    ],
    desk: [
      { system: "macOS ARM", href: "https://github.com/agentram/ovpn-desktop-manager/releases/latest/download/ovpn-desk-macos-arm64.tar.gz" },
      { system: "macOS Intel", href: "https://github.com/agentram/ovpn-desktop-manager/releases/latest/download/ovpn-desk-macos-amd64.tar.gz" },
      { system: "Windows x86-64", href: "https://github.com/agentram/ovpn-desktop-manager/releases/latest/download/ovpn-desk-windows-amd64.zip" },
      { system: "Linux x86-64", href: "https://github.com/agentram/ovpn-desktop-manager/releases/latest/download/ovpn-desk-linux-amd64.tar.gz" },
    ],
    android: [
      { system: "Android", href: "https://github.com/agentram/ovpn-android-client/releases/latest/download/o-tunnel-android.apk" },
    ],
  },
};
