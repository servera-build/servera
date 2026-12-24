package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/servera-build/servera/internal/catalog"
	"github.com/servera-build/servera/internal/model"
	"github.com/servera-build/servera/internal/protocol"
)

// MongoDB databases (ADR 0027) upgrade in place, in two steps: a newer server runs on the data as it
// is, and only when its featureCompatibilityVersion (FCV) is raised does it write what the older one
// cannot read. A server starts on the FCV of its own series, of the series right before it and of the
// last major release before it, and refuses any other without touching the data (measured with 7.0,
// 8.0, 8.2, 8.3 and 9.0, in both directions). Before another series replaces a running database, a
// deployment checks that and backs the database up. The person raises the FCV, once the apps are
// known to work: until then the older release can be deployed again.

// mongoSeries are MongoDB's release series, oldest first.
var mongoSeries = func() []string {
	var out []string
	for _, c := range catalog.Get().Engines["mongo"].Cycles {
		out = append(out, c.Cycle)
	}
	slices.SortFunc(out, func(a, b string) int {
		if seriesBefore(a, b) {
			return -1
		}
		return 1
	})
	return out
}()

// mongoMajor reports whether a series is a major release: 5.0, 6.0…, and every one before 5.0 (4.2, 4.4).
func mongoMajor(s string) bool { return strings.HasSuffix(s, ".0") || seriesBefore(s, "5.0") }

// mongoOpens reports whether a server of a series starts on data of an FCV. known is false for a
// series or an FCV newer than the catalog: that server has to say so itself.
func mongoOpens(server, fcv string) (opens, known bool) {
	at := slices.Index(mongoSeries, server)
	if at < 0 || !slices.Contains(mongoSeries, fcv) {
		return false, false
	}
	if fcv == server || at > 0 && fcv == mongoSeries[at-1] {
		return true, true
	}
	for i := at - 1; i >= 0; i-- {
		if mongoMajor(mongoSeries[i]) {
			return fcv == mongoSeries[i], true
		}
	}
	return false, true
}

// mongoNext is the series to move data of an FCV to on the way to a newer one: the next major
// release, or the newest series that opens it when no major release does (8.2 goes to 8.3 first).
func mongoNext(fcv string) string {
	next := ""
	for _, s := range mongoSeries {
		if opens, _ := mongoOpens(s, fcv); !opens || !seriesBefore(fcv, s) {
			continue
		}
		if next = s; mongoMajor(s) {
			break
		}
	}
	return next
}

// mongoImageProblem is why an image of a version cannot open the running database's data, or nil.
func mongoImageProblem(image, version string, running MongoVersionInfo) error {
	keep := "The database keeps running on its current image."
	server, _, _ := series(version)
	now, _, _ := series(running.Version)
	fcv := running.Compatibility
	if opens, known := mongoOpens(server, fcv); opens || !known {
		return nil
	}
	if seriesBefore(server, fcv) {
		return fmt.Errorf("%s runs MongoDB %s, but the data is in the format of %s, which an older release cannot open. To go back, create a MongoDB %s database and load a downloaded backup from before the upgrade into it. %s",
			image, version, fcv, server, keep)
	}
	if now != fcv {
		return fmt.Errorf("%s runs MongoDB %s, but the upgrade to %s is not finished: the data is still in the format of %s. Finish it in Settings → Version first. %s",
			image, version, now, fcv, keep)
	}
	return fmt.Errorf("MongoDB upgrades a step at a time: %s runs %s, and the data is in the format of %s. Upgrade to %s first. %s",
		image, version, fcv, mongoNext(fcv), keep)
}

// checkMongoImage refuses an image that cannot open the database's data, and backs the database up
// before it runs another release series.
func (d *deployer) checkMongoImage(ctx context.Context, dep *Deployment, sv Service, nodeID uuid.UUID) error {
	if sv.Kind != "database" || engineOf(sv.Template) != "mongo" {
		return nil
	}
	active, err := d.srv.store.ActiveDeployment(ctx, dep.ServiceID, dep.EnvironmentID)
	if errors.Is(err, ErrNotFound) {
		return nil // nothing runs on the data yet
	}
	if err != nil {
		return err
	}
	if _, digest := splitImage(dep.Image); digest != "" && active.Image == dep.Image {
		return nil // the image it runs
	}
	if active.NodeID == nil || active.Status != StatusActive {
		d.logf(dep.ID, "build", "warning: the database is not running, so its data is neither checked nor backed up first; MongoDB refuses data it cannot open and leaves it as it is")
		return nil
	}
	var probe protocol.MongoProbeResult
	if err := d.srv.hub.RequestOK(ctx, nodeID, protocol.RequestMongoProbe, protocol.MongoProbeRequest{Image: dep.Image}, nil, &probe); err != nil {
		if strings.Contains(err.Error(), "unknown request kind") {
			d.logf(dep.ID, "build", "warning: %v; update the server to have images checked before they replace a database", errProbeUnsupported)
			return d.backUpUnchecked(ctx, dep)
		}
		return fmt.Errorf("check the image: %w", err)
	}
	running, err := d.srv.mongoVersionInfo(ctx, &dbTarget{sv: sv, dep: active, engine: "mongo"})
	if err != nil {
		// MongoDB refuses what it cannot open itself; the backup is what must not be missing.
		d.logf(dep.ID, "build", "warning: the running database does not say its version, so the image is not checked: %v", err)
		return d.backUpBefore(ctx, dep, "the running release", probe.Version)
	}
	d.logf(dep.ID, "build", "MongoDB %s; the database runs %s, its data in the format of %s", probe.Version, running.Version, running.Compatibility)
	if err := mongoImageProblem(imageName(dep.Image), probe.Version, *running); err != nil {
		return err
	}
	from, _, _ := series(running.Version)
	if to, _, _ := series(probe.Version); from == to {
		return nil
	}
	return d.backUpBefore(ctx, dep, running.Version, probe.Version)
}

// ---- version and upgrade -----------------------------------------------------------------------

// MongoVersionInfo is what a running MongoDB is.
type MongoVersionInfo struct {
	Version string `json:"version"` // e.g. 8.3.18
	Image   string `json:"image"`
	// Compatibility is the release whose format the data is in: older than the server's until its
	// upgrade is finished.
	Compatibility string   `json:"compatibility" description:"The release whose format the data is in (featureCompatibilityVersion): older than the server's until its upgrade is finished."`
	Upgrades      []string `json:"upgrades" nullable:"false"` // releases it can be upgraded to in place, newest first
	// Support is how long the running release is supported (ADR 0029).
	Support *catalog.Support `json:"support,omitempty"`
}

func (s *Server) mongoVersionInfo(ctx context.Context, t *dbTarget) (*MongoVersionInfo, error) {
	info := &MongoVersionInfo{Image: imageName(t.dep.Image)}
	if _, err := s.mongoRun(ctx, t, "admin", "({ version: db.version(), compatibility: db.adminCommand({ getParameter: 1, featureCompatibilityVersion: 1 }).featureCompatibilityVersion.version })", 30*time.Second, info); err != nil {
		return nil, err
	}
	info.Upgrades = mongoUpgrades(info.Version, info.Compatibility)
	info.Support = supportOf("mongo", info.Version)
	return info, nil
}

// mongoUpgrades are the offered releases a database can move to: none before the upgrade to the one
// it runs is finished, as MongoDB asks for.
func mongoUpgrades(version, fcv string) []string {
	out := []string{}
	now, _, _ := series(version)
	if now != fcv {
		return out
	}
	for _, v := range catalog.Offered("mongo") {
		if opens, _ := mongoOpens(v, fcv); opens && seriesBefore(now, v) {
			out = append(out, v)
		}
	}
	return out
}

// mongoUpgradeImage sets a newer release as the database's image: a change to deploy, checked and
// preceded by a backup then.
func (s *Server) mongoUpgradeImage(w http.ResponseWriter, r *http.Request, t *dbTarget) {
	var in dbUpdateImageRequest
	if err := decode(r, &in); err != nil {
		s.fail(w, err)
		return
	}
	info, err := s.mongoVersionInfo(r.Context(), t)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !slices.Contains(info.Upgrades, in.Version) {
		why := "choose " + strings.Join(info.Upgrades, ", ")
		if now, _, _ := series(info.Version); now != info.Compatibility {
			why = "finish the upgrade to " + now + " first"
		} else if len(info.Upgrades) == 0 {
			why = "no newer release is offered"
		}
		s.fail(w, validationError{fmt.Errorf("MongoDB %s cannot be upgraded to %q: %s", info.Version, in.Version, why)})
		return
	}
	image := "mongo:" + in.Version
	if _, err := s.store.ChangeInstanceConfig(r.Context(), t.sv.ID, t.env.ID, func(cfg *model.ServiceConfig) error {
		cfg.Source = model.SourceConfig{Type: model.SourceImage, Image: image}
		return nil
	}); err != nil {
		s.fail(w, err)
		return
	}
	s.audit(r, &t.sv.ProjectID, "database.update_image", "service", &t.sv.ID, map[string]string{"image": image})
	writeJSON(w, http.StatusOK, dbUpdateImageResponse{Image: image})
}

// mongoFinishUpgrade moves the data to the format of the release that runs. From then on an older
// release cannot open it. One that was broken off goes on where it was.
func (s *Server) mongoFinishUpgrade(ctx context.Context, t *dbTarget) (string, error) {
	info, err := s.mongoVersionInfo(ctx, t)
	if err != nil {
		return "", err
	}
	now, major, _ := series(info.Version)
	if now == info.Compatibility {
		return "", conflictError{fmt.Errorf("the upgrade to MongoDB %s is finished already", now)}
	}
	confirm := ""
	if major >= 7 {
		confirm = ", confirm: true" // asked for since 7.0, and unknown before
	}
	var ok any
	if _, err := s.mongoRun(ctx, t, "admin", "db.adminCommand({ setFeatureCompatibilityVersion: "+jsLit(now)+confirm+" })", 2*time.Minute, &ok); err != nil {
		return "", err
	}
	return "The upgrade to MongoDB " + now + " is finished.", nil
}
