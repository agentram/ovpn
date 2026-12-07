package deploy

import "strings"

// DeliveryListen is the loopback address of the delivery service inside the web container's
// network namespace. Only nginx in that namespace can reach it.
const DeliveryListen = "127.0.0.1:8088"

// RemoteDeliveryDir holds bundles pushed from the control workspace and invitation state.
const RemoteDeliveryDir = RemoteDir + "/delivery"

const deliveryService = `  ovpn-delivery:
    image: ${OVPN_AGENT_IMAGE}
    container_name: ovpn-delivery
    restart: unless-stopped
    command: ["/usr/local/bin/ovpn-agent", "delivery", "--listen", "` + DeliveryListen + `", "--bundle-dir", "/srv/delivery/bundles", "--invite-dir", "/srv/delivery/invites"]
    network_mode: "service:ovpn-web"
    read_only: true
    security_opt:
      - no-new-privileges:true
    volumes:
      - ./agent/ovpn-agent:/usr/local/bin/ovpn-agent:ro
      - ./delivery/bundles:/srv/delivery/bundles:ro
      - ./delivery/invites:/srv/delivery/invites
    depends_on:
      - ovpn-web
    logging:
      driver: json-file
      options:
        max-size: "5m"
        max-file: "3"

`

func injectSubscriptionDelivery(compose []byte) []byte {
	marker := "  # OVPN_CAMOUFLAGE_WEB_SERVICE\n"
	return []byte(strings.Replace(string(compose), marker, deliveryService+marker, 1))
}

// deliveryLocations forward only the delivery routes. Access logging stays off and upstream errors
// are not logged: subscription URLs and activation bodies are credentials.
const deliveryLocations = `
  location = /health {
    proxy_pass http://` + DeliveryListen + `;
    error_log /dev/null emerg;
  }
  location ^~ /sub/ {
    proxy_pass http://` + DeliveryListen + `;
    error_log /dev/null emerg;
  }
  location = /activate {
    proxy_pass http://` + DeliveryListen + `;
    error_log /dev/null emerg;
  }
  location ^~ /device/ {
    proxy_pass http://` + DeliveryListen + `;
    error_log /dev/null emerg;
  }
`

func withDeliveryLocations(nginx []byte) []byte {
	text := string(nginx)
	i := strings.Index(text, "  location / {")
	if i < 0 {
		return nginx
	}
	return []byte(text[:i] + strings.TrimPrefix(deliveryLocations, "\n") + "\n" + text[i:])
}
