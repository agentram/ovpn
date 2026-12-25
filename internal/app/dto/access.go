package dto

// AccessRequest asks to install an SSH key of the workspace on a server that has only a password.
type AccessRequest struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	User string `json:"user"`
	// Password is used for one login and is never saved or logged.
	Password string `json:"password"`
	// Fingerprint is the host key that the operator confirmed.
	Fingerprint string `json:"fingerprint"`
}

// Access is the key that opens the server from now on.
type Access struct {
	Identity string `json:"identity"`
}
