package deploy

import (
	"strconv"
	"strings"

	"xraykeeper/internal/subscription"
)

// DeliveryListen is the loopback address of the delivery service inside the web container's
// network namespace. Only nginx in that namespace can reach it.
const DeliveryListen = "127.0.0.1:8088"

// RemoteDeliveryDir holds bundles pushed from the control workspace and invitation state.
const RemoteDeliveryDir = RemoteDir + "/delivery"

const deliveryService = `  xraykeeper-delivery:
    image: ${XRAYKEEPER_AGENT_IMAGE}
    container_name: xraykeeper-delivery
    restart: unless-stopped
    command: ["/usr/local/bin/xraykeeper-agent", "delivery", "--listen", "` + DeliveryListen + `", "--bundle-dir", "/srv/delivery/bundles", "--invite-dir", "/srv/delivery/invites"]
    network_mode: "service:xraykeeper-web"
    # XRAYKEEPER_DELIVERY_ENVIRONMENT
    read_only: true
    security_opt:
      - no-new-privileges:true
    volumes:
      - ./agent/xraykeeper-agent:/usr/local/bin/xraykeeper-agent:ro
      - ./delivery/bundles:/srv/delivery/bundles:ro
      - ./delivery/invites:/srv/delivery/invites
    depends_on:
      - xraykeeper-web
    logging:
      driver: json-file
      options:
        max-size: "5m"
        max-file: "3"

`

// injectSubscriptionDelivery adds the delivery service. It learns its public address from here,
// because the name in a request can be anything.
func injectSubscriptionDelivery(compose []byte, origin string) []byte {
	environment := ""
	if origin != "" {
		environment = "    environment:\n      " + subscription.PublicOriginEnv + ": " + strconv.Quote(origin) + "\n"
	}
	service := strings.Replace(deliveryService, "    # XRAYKEEPER_DELIVERY_ENVIRONMENT\n", environment, 1)
	marker := "  # XRAYKEEPER_CAMOUFLAGE_WEB_SERVICE\n"
	return []byte(strings.Replace(string(compose), marker, service+marker, 1))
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
