package installer

import "time"

const (
	optYes    = "yes"
	optNone   = "none"
	optDHCP   = "dhcp"
	optAuto   = "auto"
	optStatic = "static"
)

const madeTrust = "warn until they trust the Proxmox VE CA.\nCompare the SHA-256 they show with the one above"

const (
	stepStartName       = "start"
	stepAddressName     = "address"
	stepNetworkName     = "network"
	stepCertificateName = "certificate"
	stepInstallName     = "install"
	stepUpdatesName     = "updates"
	stepEntryName       = "entry"
)

const (
	settingFamily    = "family"
	settingNetwork   = "network"
	settingVLAN      = "vlan"
	settingV4Mode    = "v4mode"
	settingV4Addr    = "v4addr"
	settingV4Gateway = "v4gateway"
	settingV6Mode    = "v6mode"
	settingV6Addr    = "v6addr"
	settingV6Gateway = "v6gateway"
	settingDNS       = "dns"
	settingMTU       = "mtu"
	settingCTID      = "ctid"
	settingHostname  = "hostname"
	settingName      = "name"
	settingCert      = "cert"
	settingStorage   = "storage"
	settingTemplate  = "template"
	settingAPI       = "api"
	settingProxies   = "proxies"
	settingEntry     = "entry"
	settingTrust     = "trust"
	settingAPIHost   = "apihost"
	settingOutside   = "outside"
)

const netTries = 15

const (
	permFile = 0o600
	permDir  = 0o700
	permExec = 0o755
)

const (
	probeTimeout    = 15 * time.Second
	certMinValidity = 24 * time.Hour
	serialBits      = 126
	fetchRetries    = 8
	sha512Hex       = 128
	kibPerMiB       = 1024
	kibPerGiB       = 1 << 20
	maxSuggestBits  = 29
	ipv4Bits        = 32
	bitsPerByte     = 8
	cleanupTimeout  = 2 * time.Minute
	commandStopWait = 30 * time.Second
	dialTimeout     = 5 * time.Second
	httpTimeout     = 10 * time.Second
	stepPause       = 2 * time.Second
	dfMinLines      = 2
	dfFields        = 4
	defaultWidth    = 80
	defaultHeight   = 24
	barWidth        = 24
	formMargin      = 2
	listChrome      = 12 // the rows a list's header, title and footer take
	minListRows     = 4
	certNoteRows    = 6
	vlanMax         = 4094
	ctidMin         = 100
	ctidMax         = 999999999
	defaultMTU      = 1500
	mtuMin          = 576
	mtuMax          = 65535
	eventBuffer     = 256
	firstLineParts  = 2
	upgradeFactor   = 3
	upgradeSlackKiB = 65536
	dfAvailable     = 3
	certPEMSize     = 1024
)

const (
	rankLocal = 1
	rankDir   = 2
	rankNFS   = 3
	rankCIFS  = 4
	rankCeph  = 5
)
