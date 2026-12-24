package server

import (
	"context"
	"errors"
	"fmt"
	"github.com/servera-build/servera/internal/catalog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/dbengine"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
	"github.com/servera-build/servera/internal/words"
)

// MySQL and MariaDB databases (ADR 0027) upgrade in place: a newer server converts the data when
// it first opens it. Before an image replaces a running database, a deployment checks the image
// can open the data, measured against both servers: MySQL refuses data written by a newer release
// ("Downgrade is only permitted between patch releases") and MariaDB opens it without supporting
// it; neither opens the other's files; MySQL upgrades one LTS at a time. An upgrade is preceded by
// a backup of the running database. The check runs before the database stops.

// mysqlLTS are MySQL's long-term releases, oldest first: an upgrade may reach the next one.
var mysqlLTS = []string{"5.7", "8.0", "8.4", "9.7"}

// series is a version's major.minor, and the two as numbers for comparing.
func series(v string) (string, int, int) {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return "", 0, 0
	}
	maj, _ := strconv.Atoi(parts[0])
	min, _ := strconv.Atoi(parts[1])
	return parts[0] + "." + parts[1], maj, min
}

// seriesBefore reports whether a release series comes before another.
func seriesBefore(a, b string) bool {
	_, am, an := series(a + ".0")
	_, bm, bn := series(b + ".0")
	return am < bm || am == bm && an < bn
}

// mysqlUpgradeLimit is the newest series MySQL data of a series may be opened by: the next LTS
// after an LTS, or the next LTS for an innovation release. "" when no limit is known.
func mysqlUpgradeLimit(dataSeries string) string {
	for _, lts := range mysqlLTS {
		if seriesBefore(dataSeries, lts) {
			return lts
		}
	}
	return ""
}

// mysqlImageProblem is why an image cannot open a volume's data, or nil.
func mysqlImageProblem(image string, p protocol.MySQLProbeResult) error {
	keep := "The database keeps running on its current image."
	name := map[string]string{"mysql": "MySQL", "mariadb": "MariaDB"}
	if p.DataFlavor == "" {
		return nil // a new volume
	}
	if p.DataFlavor != p.Flavor {
		return fmt.Errorf("%s runs %s, but the data was written by %s, and neither can open the other's files. To move, create a %s database and copy the data into it. %s",
			image, name[p.Flavor], name[p.DataFlavor], name[p.Flavor], keep)
	}
	if p.DataVersion == "" || p.Version == "" {
		return nil // MySQL before 8.0.35 kept no history: the server checks itself
	}
	img, _, _ := series(p.Version)
	data, _, _ := series(p.DataVersion)
	if seriesBefore(img, data) {
		return fmt.Errorf("%s runs %s %s, but the data was last opened by %s %s: a database cannot go back to an older release (only between patch releases of one). %s",
			image, name[p.Flavor], p.Version, name[p.Flavor], p.DataVersion, keep)
	}
	if p.Flavor == "mysql" {
		if limit := mysqlUpgradeLimit(data); limit != "" && seriesBefore(limit, img) {
			return fmt.Errorf("MySQL upgrades one LTS release at a time: data of %s opens with %s at most, and %s runs %s. Upgrade to %s first. %s",
				data, limit, image, p.Version, limit, keep)
		}
	}
	return nil
}

// mysqlUpgrade reports whether an image opens the data with a newer series than wrote it.
func mysqlUpgrade(p protocol.MySQLProbeResult) bool {
	if p.DataVersion == "" || p.DataFlavor != p.Flavor {
		return false
	}
	img, _, _ := series(p.Version)
	data, _, _ := series(p.DataVersion)
	return seriesBefore(data, img)
}

func (s *Server) mysqlProbe(ctx context.Context, nodeID uuid.UUID, req protocol.MySQLProbeRequest) (protocol.MySQLProbeResult, error) {
	var res protocol.MySQLProbeResult
	err := s.hub.RequestOK(ctx, nodeID, protocol.RequestMySQLProbe, req, nil, &res)
	return res, err
}

// checkMySQLImage refuses an image that cannot open the database's data, and backs the database
// up before an upgrade: there is no way back from one.
func (d *deployer) checkMySQLImage(ctx context.Context, dep *Deployment, cfg *model.ServiceConfig, sv Service, nodeID uuid.UUID) error {
	if sv.Kind != "database" || engineOf(sv.Template) != "mysql" {
		return nil
	}
	vols, err := d.srv.store.ServiceVolumes(ctx, dep.ServiceID, dep.EnvironmentID)
	if err != nil || len(vols) == 0 {
		return err
	}
	probe, err := d.srv.mysqlProbe(ctx, nodeID, protocol.MySQLProbeRequest{Image: dep.Image, Volume: vols[0].DockerName()})
	if err != nil {
		if strings.Contains(err.Error(), "unknown request kind") {
			d.logf(dep.ID, "build", "warning: %v; update the server to have images checked before they replace a database", errProbeUnsupported)
			return d.backUpUnchecked(ctx, dep)
		}
		return fmt.Errorf("check the image: %w", err)
	}
	if probe.DataFlavor != "" {
		d.logf(dep.ID, "build", "%s %s; the data was last opened by %s %s", probe.Flavor, probe.Version, probe.DataFlavor, firstNonEmpty(probe.DataVersion, "an unrecorded version"))
	}
	if err := mysqlImageProblem(imageName(dep.Image), probe); err != nil {
		return err
	}
	if !mysqlUpgrade(probe) {
		return nil
	}
	active, err := d.srv.store.ActiveDeployment(ctx, dep.ServiceID, dep.EnvironmentID)
	if err != nil || active.Status != StatusActive {
		d.logf(dep.ID, "build", "warning: the database is not running, so it is upgraded from %s to %s without a backup first", probe.DataVersion, probe.Version)
		return nil
	}
	return d.backUpBefore(ctx, dep, probe.DataVersion, probe.Version)
}

// backUpUnchecked backs a running database up before an image of which its server cannot say what it
// runs: it may be another release.
func (d *deployer) backUpUnchecked(ctx context.Context, dep *Deployment) error {
	active, err := d.srv.store.ActiveDeployment(ctx, dep.ServiceID, dep.EnvironmentID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if active.Status != StatusActive || active.Image == dep.Image {
		return nil
	}
	return d.backUpBefore(ctx, dep, imageName(active.Image), imageName(dep.Image))
}

// backUpBefore backs a running database up before its deployment moves it to another release, and
// fails the deployment when that backup fails.
func (d *deployer) backUpBefore(ctx context.Context, dep *Deployment, from, to string) error {
	d.logf(dep.ID, "build", "Backing the database up before moving it from %s to %s", from, to)
	b, err := d.srv.runBackup(ctx, dep.ServiceID, dep.EnvironmentID, "pre-upgrade")
	if err == nil && b.Status != "succeeded" {
		err = errors.New(firstNonEmpty(b.StatusDetail, b.Status))
	}
	if err != nil {
		return fmt.Errorf("the backup failed, so the database keeps running as it is: %w", err)
	}
	d.logf(dep.ID, "build", "Backed up (%s)", words.Bytes(float64(b.SizeBytes)))
	return nil
}

// ---- version and upgrade -----------------------------------------------------------------------

type MySQLVersionInfo struct {
	Flavor   string   `json:"flavor" enum:"mysql,mariadb"`
	Version  string   `json:"version"` // e.g. 8.4.13
	Image    string   `json:"image"`
	Upgrades []string `json:"upgrades" nullable:"false"` // LTS releases it can be upgraded to in place, newest first
	// Support is how long the running release is supported (ADR 0029).
	Support *catalog.Support `json:"support,omitempty"`
}

func (s *Server) mysqlVersionInfo(ctx context.Context, t *dbTarget) (*MySQLVersionInfo, error) {
	res, err := s.dbExec(ctx, t, []string{"sh", "-c", `MYSQL_PWD="$MYSQL_ROOT_PASSWORD" "` + dbengine.Of(t.sv.Template).Client + `" -h 127.0.0.1 -u root -N -B -e "select version()"`},
		nil, "", 30*time.Second)
	if err == nil && res.ExitCode != 0 {
		err = errors.New(strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		return nil, err
	}
	raw := strings.TrimSpace(res.Stdout)
	info := &MySQLVersionInfo{Flavor: "mysql", Version: mysqlVersionOf(raw), Image: imageName(t.dep.Image), Upgrades: []string{}}
	if strings.Contains(strings.ToLower(raw), "mariadb") {
		info.Flavor = "mariadb"
	}
	cur, _, _ := series(info.Version)
	tpl, _ := templateByKey(info.Flavor)
	limit := ""
	if info.Flavor == "mysql" {
		limit = mysqlUpgradeLimit(cur)
	}
	for _, v := range tpl.Versions {
		if seriesBefore(cur, v) && (limit == "" || !seriesBefore(limit, v)) {
			info.Upgrades = append(info.Upgrades, v)
		}
	}
	info.Support = supportOf(info.Flavor, info.Version)
	return info, nil
}

// mysqlVersionOf is the x.y.z of a server's version string ("8.4.13", "12.3.4-MariaDB-ubu2404").
func mysqlVersionOf(raw string) string {
	v, _, _ := strings.Cut(raw, "-")
	return strings.TrimSpace(v)
}

// mysqlUpgradeImage sets a newer LTS release as the database's image: a change to deploy, checked
// and preceded by a backup then.
func (s *Server) mysqlUpgradeImage(w http.ResponseWriter, r *http.Request, t *dbTarget) {
	var in dbUpdateImageRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	info, err := s.mysqlVersionInfo(r.Context(), t)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !slices.Contains(info.Upgrades, in.Version) {
		s.fail(w, validationError{fmt.Errorf("%s %s cannot be upgraded to %q; choose %s", info.Flavor, info.Version, in.Version, strings.Join(info.Upgrades, ", "))})
		return
	}
	image := info.Flavor + ":" + in.Version
	_, err = s.store.ChangeInstanceConfig(r.Context(), t.sv.ID, t.env.ID, func(cfg *model.ServiceConfig) error {
		cfg.Source = model.SourceConfig{Type: model.SourceImage, Image: image}
		return nil
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &t.sv.ProjectID, "database.update_image", "service", &t.sv.ID, map[string]string{"image": image})
	writeJSON(w, http.StatusOK, dbUpdateImageResponse{Image: image})
}
