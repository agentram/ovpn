// The only place to change when a companion app or a download becomes public.
//
// public: while an app is false, the site shows it without a link to its repository.
// Set it to true once the repository below is public.
//
// downloads: files on GitHub Releases. A list that is empty shows nothing at all. Add an
// entry only when the file exists. File names without a version keep working after a release.
window.XRAYKEEPER_SITE = {
  public: { desk: true, android: true, ios: false },
  links: {
    desk: "https://github.com/agentram/xraykeeper-desk",
    android: "https://github.com/agentram/xraykeeper-android",
    ios: "https://github.com/agentram/xraykeeper-ios",
  },
  downloads: {
    core: [
      { system: "macOS ARM", href: "https://github.com/agentram/xraykeeper/releases/latest/download/xraykeeper-macos-arm64.tar.gz" },
      { system: "macOS Intel", href: "https://github.com/agentram/xraykeeper/releases/latest/download/xraykeeper-macos-amd64.tar.gz" },
      { system: "Linux x86-64", href: "https://github.com/agentram/xraykeeper/releases/latest/download/xraykeeper-linux-amd64.tar.gz" },
      { system: "Linux ARM64", href: "https://github.com/agentram/xraykeeper/releases/latest/download/xraykeeper-linux-arm64.tar.gz" },
      { system: "Windows x86-64", href: "https://github.com/agentram/xraykeeper/releases/latest/download/xraykeeper-windows-amd64.zip" },
    ],
    desk: [
      { system: "macOS ARM", href: "https://github.com/agentram/xraykeeper-desk/releases/latest/download/xraykeeper-desk-macos-arm64.tar.gz" },
      { system: "macOS Intel", href: "https://github.com/agentram/xraykeeper-desk/releases/latest/download/xraykeeper-desk-macos-amd64.tar.gz" },
      { system: "Windows x86-64", href: "https://github.com/agentram/xraykeeper-desk/releases/latest/download/xraykeeper-desk-windows-amd64.zip" },
      { system: "Linux x86-64", href: "https://github.com/agentram/xraykeeper-desk/releases/latest/download/xraykeeper-desk-linux-amd64.tar.gz" },
    ],
    android: [
      { system: "Android", href: "https://github.com/agentram/xraykeeper-android/releases/latest/download/xraykeeper-tunnel-android.apk" },
    ],
  },
};
