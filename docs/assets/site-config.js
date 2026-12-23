// The only switch for the companion apps.
//
// While appsPublic is false, the site names OVPN Desk and O Tunnel but links to
// neither. Set it to true once the repositories below are public: every
// "coming soon" note is replaced by its link or button, and the footer names one
// licence for all of them. Check that each repository carries it first.
window.OVPN_SITE = {
  appsPublic: false,
  links: {
    desk: "https://github.com/agentram/ovpn-desktop-manager",
    android: "https://github.com/agentram/ovpn-android-client",
    ios: "https://github.com/agentram/ovpn-ios-client",
  },
};
