package backup

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Reason says why a backup was made. It is a part of the archive name, so it is known where old
// archives are removed: on the server too, and without the workspace.
type Reason string

const (
	ReasonUpdate  Reason = "update"
	ReasonDeploy  Reason = "deploy"
	ReasonRestore Reason = "restore"
	ReasonManual  Reason = "manual"
	// ReasonServer is a change of server settings.
	ReasonServer Reason = "server"
	// ReasonService is a restart or a change of monitoring or debug recording.
	ReasonService Reason = "service"
	ReasonUser    Reason = "user"
	// ReasonUnknown marks an archive from before 1.24.0.
	ReasonUnknown Reason = ""
)

// Label describes the reason for a person.
func (r Reason) Label() string {
	switch r {
	case ReasonUpdate, ReasonDeploy, ReasonRestore:
		return "before " + string(r)
	case ReasonManual:
		return "by hand"
	case ReasonServer, ReasonService, ReasonUser:
		return string(r) + " change"
	case ReasonUnknown:
		return "not recorded"
	}
	return string(r) // A reason of a later version.
}

// frequent reports the reasons of everyday changes. They are counted apart, so that they never
// push out the backup from before an update. An unknown reason is not one of them.
func (r Reason) frequent() bool { return r == ReasonUser || r == ReasonService }

// Archives kept in one place: 21 at most, which is both groups, the latest update and one for each
// of the six days before today.
const (
	keepPerGroup = 7 // the latest of everyday changes, and as many of all others
	keepDays     = 7 // the latest of each of these days, today included
)

// Archive is a backup file.
type Archive struct {
	Path    string
	Reason  Reason
	Created time.Time
	Size    int64
}

const archiveTime = "20060102T150405.000000000"

// The dot after the reason cannot be a part of a server name in a file name; see archiveName.
// Archives of earlier versions have no reason. Those versions remove what matches <server>-*.tgz
// and xraykeeper-local-*.tgz, so they leave the archives of this one alone.
var (
	remoteArchive = regexp.MustCompile(`^(?:([a-z]+)\.)?([A-Za-z0-9_-]+)-([0-9]{8}T[0-9]{6}(?:\.[0-9]+)?)\.tgz$`)
	localArchive  = regexp.MustCompile(`^xraykeeper-([a-z]+)-([0-9]{8}T[0-9]{6}(?:\.[0-9]+)?)\.tgz$`)
	listedArchive = regexp.MustCompile(`^ARCHIVE ([0-9]+)(?:\.[0-9]+)? ([0-9]+) (/\S+)$`)
	listedNow     = regexp.MustCompile(`^NOW ([0-9]+)$`)
)

func remoteArchiveName(server string, reason Reason, now time.Time) string {
	return string(reason) + "." + server + "-" + now.UTC().Format(archiveTime) + ".tgz"
}

func localArchiveName(reason Reason, now time.Time) string {
	return "xraykeeper-" + string(reason) + "-" + now.UTC().Format(archiveTime) + ".tgz"
}

// expired returns the archives to remove. The paths in keep stay in any case.
func expired(archives []Archive, now time.Time, keep ...string) []Archive {
	sorted := append([]Archive(nil), archives...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if !sorted[i].Created.Equal(sorted[j].Created) {
			return sorted[i].Created.After(sorted[j].Created)
		}
		return sorted[i].Path > sorted[j].Path
	})
	pinned := map[string]bool{}
	for _, path := range keep {
		pinned[path] = true
	}
	const day = 24 * 60 * 60
	today := now.Unix() / day
	group := map[bool]int{}
	days := map[int64]bool{}
	updates := 0
	var old []Archive
	for _, archive := range sorted {
		group[archive.Reason.frequent()]++
		stays := group[archive.Reason.frequent()] <= keepPerGroup || pinned[archive.Path]
		if archive.Reason == ReasonUpdate {
			updates++
			stays = stays || updates == 1
		}
		if created := archive.Created.Unix() / day; created <= today && today-created < keepDays && !days[created] {
			days[created] = true
			stays = true
		}
		if !stays {
			old = append(old, archive)
		}
	}
	return old
}

// ListLocal returns the workspace backups in dir, newest first.
func ListLocal(dir string) ([]Archive, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var archives []Archive
	for _, entry := range entries {
		match := localArchive.FindStringSubmatch(entry.Name())
		if match == nil || !entry.Type().IsRegular() {
			continue
		}
		created, err := time.Parse("20060102T150405", match[2])
		if err != nil {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		reason := Reason(match[1])
		if reason == "local" {
			reason = ReasonUnknown // The name that earlier versions gave every archive.
		}
		archives = append(archives, Archive{Path: filepath.Join(dir, entry.Name()), Reason: reason, Created: created, Size: info.Size()})
	}
	newestFirst(archives)
	return archives, nil
}

func pruneLocal(dir string, now time.Time, keep string) error {
	archives, err := ListLocal(dir)
	if err != nil {
		return err
	}
	for _, archive := range expired(archives, now, keep) {
		if err := os.Remove(archive.Path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// parseRemoteList reads the output of remoteListScript: the archives of one server, newest
// first, and the time on the server. Their dates come from the clock of the server.
func parseRemoteList(output, server string) (archives []Archive, now time.Time) {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if match := listedNow.FindStringSubmatch(line); match != nil {
			seconds, _ := strconv.ParseInt(match[1], 10, 64)
			now = time.Unix(seconds, 0).UTC()
			continue
		}
		match := listedArchive.FindStringSubmatch(line)
		if match == nil || !safeArchivePath(match[3]) {
			continue
		}
		name := remoteArchive.FindStringSubmatch(path.Base(match[3]))
		if name == nil || name[2] != server {
			continue
		}
		seconds, _ := strconv.ParseInt(match[1], 10, 64)
		size, _ := strconv.ParseInt(match[2], 10, 64)
		archives = append(archives, Archive{Path: match[3], Reason: Reason(name[1]), Created: time.Unix(seconds, 0).UTC(), Size: size})
	}
	newestFirst(archives)
	return archives, now
}

func newestFirst(archives []Archive) {
	sort.SliceStable(archives, func(i, j int) bool { return archives[i].Created.After(archives[j].Created) })
}
