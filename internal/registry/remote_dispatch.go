package registry

import (
	"context"
	"encoding/json"
	"time"

	"github.com/carlosframework/platform/internal/replicas"
)

type remoteRequest struct {
	Assignment        replicas.Assignment
	ReplicaLife       string
	HAJournal         haJournalRequest
	Lifetime, Receipt string
	Revision          uint64
	Duty              DutyState
	Wake              HAWakeImport
	Adoption          HAAdoption
	Method            string
	Deadline          int64
	CallbackError     string
	CallbackFailed    bool
	Host              string
	Owner             ClaimOwnership
	Expected          string
	Next              string
	Observed          Route
	Journal           string
	Targets           []ClaimRow
	ObservedValue     Timer
	T                 Timer
	Name              string
	Registration      string
	Status            string
	Now               int64
	Id                string
	Retirement        string
	Old               ColdRows
	NextValue         ColdRows
	F                 Fleet
	B                 FleetBox
	Fleet             string
	Label             string
	TokenHash         string
	Tags              string
	Pub               string
	KeyFP             string
	By                string
	IdValue           int64
	Sqid              string
	TValue            Route
	Op                string
	ExpectOp          string
	Pair              Pair
	ExpectPair        Pair
	ToOp              string
	FromOp            string
	Account           string
	Channel           string
	From              string
	To                string
	FromDB            string
	FromSock          string
	ToDB              string
	ToSock            string
	Backing           string
	Unit              string
	Class             string
	Addr              string
	Addrs             string
	Health            string
	Steering          string
	AssetsOff         bool
	AssetGen          string
	PagesOff          bool
	ImageKeys         string
	UpdateSettings    string
	BuildState        string
	Replicas          string
	Replica           bool
	Hash              string
	SignIn            string
	RateLimit         string
	Hosts             []string
	Env               string
	Tunnel            string
	Target            string
	CheckedAt         int64
	At                int64
	Ver               string
	Prev              string
	On                bool
	Due               int64
	Seed              string
	Args              string
	Idle              int
	MaxRun            int
	A                 RouteAlias
	Alias             string
	W                 WildcardDomain
	RDs               []RegionalDomain
	Names             map[string]string // SetAccountNamespaces
	EdgeRules         EdgeRulesRow      // SetEdgeRules, DeleteEdgeRules
	P                 RoutePath
	PathUpserts       []RoutePath // ApplyPaths
	PathDeletes       [][2]string // ApplyPaths
	Prefix            string
	Path              string
	Rows              []Timer
	Limit             int
	ExcludeHosts      []string
	Ms                int64
	Attempts          int
	NextAt            int64
	Kind              string
	Alive             map[string]bool
	DoneBefore        int64
	Keep              map[string]bool
	ExpectGood        GoodBuild
	NextGood          GoodBuild

	// SetPolicy's four columns (#328, #329, #1743).
	EgressAllow     string
	Size            string
	ProcessSizes    string
	PolicyExpiresAt string
	// SetEgressAllowIf's expected column (#1732); its new one is EgressAllow.
	ExpectEgressAllow string

	// SetFleetAssignment's two columns (managed fleets 1b).
	Assigned string
	Moved    bool

	// The link doors (linked deployments §6.2).
	Link   LinkChannel
	LinkID string
	Seq    uint64
	SeenAt time.Time

	// The home side of a link (homelink.go).
	HomeLink    HomeLink
	HomeLinkApp HomeLinkApp
}

type remoteResponse struct {
	HAJournal  haJournalResponse
	Duty       DutyState
	Import     ImportResult
	Adoption   HAAdoption
	Failed     bool
	Error      string
	ErrorKind  int
	Callback   string
	Held       []Route
	Archives   []ClaimRowArchive
	Timer      *Timer
	Changed    bool
	Fleet      *Fleet
	Fleets     []Fleet
	FleetBoxes []FleetBox
	StringMap  map[string]string
	Number64   int64
	Text       string
	Accounts   []Account
	Routes     []Route
	Route      *Route
	Aliases    []RouteAlias
	Wildcards  []WildcardDomain
	Regional   []RegionalDomain
	Paths      []RoutePath
	PathGens   [2]PathsGen // ApplyPaths: the generation before and after
	PathGen    PathsGen    // PathsGeneration
	Timers     []Timer
	Number     int
	Times      map[string]int64
	Hosts      []string
	LinkSeen   map[string]LinkSeen
	EdgeRules  []EdgeRulesRow // ListEdgeRules

	// The home side of a link (homelink.go).
	HomeLink     *HomeLink
	HomeLinkApp  *HomeLinkApp
	HomeLinkApps []HomeLinkApp
}

func (r *Registry) dispatchRemote(ctx context.Context, q remoteRequest, callback func(remoteResponse) error) (out remoteResponse, err error) {
	switch q.Method {
	case "HAJournal":
		out.HAJournal, err = r.haJournal(ctx, q.HAJournal)
	case "AdvanceHADuty":
		err = r.AdvanceHADuty(ctx, q.Host)
	case "HADuty":
		out.Duty, out.Changed, err = r.HADuty(q.Host, q.Lifetime)
	case "LoadDuty":
		out.Duty, err = r.LoadDuty(ctx, q.Host, q.Lifetime)
	case "BindHADuty":
		out.Changed, err = r.BindHADuty(ctx, q.Host, q.Pair, q.Lifetime, q.Revision)
	case "CompareDuty":
		out.Changed, err = r.CompareDuty(ctx, q.Host, q.Lifetime, q.Revision, q.Duty)
	case "ReplaceHAWake":
		err = r.ReplaceHAWake(ctx, q.Host, q.Wake)
	case "ImportHAWake":
		out.Import, err = r.ImportHAWake(ctx, q.Host, q.Pair, q.Wake)
	case "HAAdoption":
		out.Adoption, out.Changed, err = r.HAAdoption(ctx, q.Host, q.Lifetime, q.Receipt)
	case "CompareHAAdoption":
		out.Changed, err = r.CompareHAAdoption(ctx, q.Host, q.Pair, q.Revision, q.Expected, q.Adoption)

	case "ArtifactHosts":
		out.Hosts, err = r.ArtifactHosts()
	case "SetClaimHold":
		err = r.SetClaimHold(ctx, q.Host, q.Owner, q.Expected, q.Next)
	case "AdoptClaimRoute":
		err = r.AdoptClaimRoute(ctx, q.Observed, q.Owner)
	case "RetireClaimRows":
		err = r.RetireClaimRows(ctx, q.Journal, q.Targets, func(archives []ClaimRowArchive) error {
			return callback(remoteResponse{Callback: "archives", Archives: archives})
		})
	case "AdoptClaimTimer":
		err = r.AdoptClaimTimer(ctx, q.ObservedValue, q.Owner)
	case "MaterializeTimerRegistration":
		out.Timer, err = r.MaterializeTimerRegistration(q.T, q.Expected)
	case "DeleteTimerOwnedRegistration":
		err = r.DeleteTimerOwnedRegistration(q.T)
	case "UpsertTimerRegistration":
		out.Timer, err = r.UpsertTimerRegistration(q.T, q.Expected)
	case "SetTimerStatusRegistration":
		err = r.SetTimerStatusRegistration(q.Host, q.Name, q.Registration, q.Status)
	case "FireTimerNowRegistration":
		err = r.FireTimerNowRegistration(q.Host, q.Name, q.Registration, q.Now)
	case "ReviseRecoveryHandover":
		err = r.ReviseRecoveryHandover(ctx, q.Id, q.Expected, q.Journal)
	case "PendingRecoveryHandovers":
		var bodies map[string]string
		bodies, err = r.PendingRecoveryHandovers(ctx)
		if err == nil {
			var raw []byte
			raw, err = json.Marshal(bodies)
			out.Text = string(raw)
		}
	case "BeginRecoveryHandover":
		err = r.BeginRecoveryHandover(ctx, q.Id, q.Journal)
	case "PendingRecoveryHandover":
		out.Text, err = r.PendingRecoveryHandover(ctx, q.Id)
	case "CompleteRecoveryHandover":
		err = r.CompleteRecoveryHandover(ctx, q.Id, q.Journal)
	case "RebindClaimRows":
		err = r.RebindClaimRows(ctx, q.Old, q.NextValue)
	case "RestoreClaimRows":
		err = r.RestoreClaimRows(ctx, q.Id, q.Retirement, q.Old, q.NextValue)
	case "UpsertFleet":
		err = r.UpsertFleet(q.F)
	case "CreateFleet":
		out.Changed, err = r.CreateFleet(q.F)
	case "DeleteEmptyManagedFleet":
		out.Changed, err = r.DeleteEmptyManagedFleet(q.F.Name, q.F.Account)
	case "SetManagedFleetBucket":
		out.Changed, err = r.SetManagedFleetBucket(q.F.Name, q.F.Account, q.F.Bucket)
	case "GetFleet":
		out.Fleet, err = r.GetFleetContext(ctx, q.Name)
	case "ListFleets":
		out.Fleets, err = r.ListFleets()
	case "SetFleetSecretsKey":
		err = r.SetFleetSecretsKey(q.Name, q.Pub, q.KeyFP, q.By, q.At)
	case "AddManagedFleetBox":
		err = r.AddManagedFleetBox(q.B, q.At)
	case "AddFleetBox":
		err = r.AddFleetBox(q.B)
	case "SetFleetBoxToken":
		err = r.SetFleetBoxToken(q.Fleet, q.Label, q.TokenHash)
	case "SetFleetBoxTags":
		err = r.SetFleetBoxTags(q.Fleet, q.Label, q.Tags)
	case "SetFleetBoxStatus":
		err = r.SetFleetBoxStatus(q.Fleet, q.Label, q.Status)
	case "ClearFleetBoxDraining":
		out.Changed, err = r.ClearFleetBoxDraining(q.Fleet, q.Label, q.At)
	case "SetFleetBoxDraining":
		out.Number64, err = r.SetFleetBoxDraining(q.Fleet, q.Label, q.At)
	case "MarkFleetBoxLabelled":
		err = r.MarkFleetBoxLabelled(q.Fleet, q.Label, q.At)
	case "ListFleetBoxes":
		out.FleetBoxes, err = r.ListFleetBoxesContext(ctx, q.Fleet)
	case "FleetChannelAuth":
		out.StringMap, err = r.FleetChannelAuth()
	case "PutLinkChannel":
		out.Changed, err = r.PutLinkChannel(q.Link)
	case "RevokeLinkChannel":
		out.Changed, err = r.RevokeLinkChannel(q.LinkID)
	case "LinkChannelAuth":
		out.StringMap, err = r.LinkChannelAuth()
	case "LinkOwners":
		out.StringMap, err = r.LinkOwners()
	case "SetLinkSeen":
		err = r.SetLinkSeen(q.LinkID, q.Seq, q.On, q.SeenAt)
	case "ResetLinkSeen":
		err = r.ResetLinkSeen()
	case "LinkSeen":
		out.LinkSeen, err = r.LinkSeen()
	case "LinkForwards":
		out.Routes, err = r.LinkForwards(q.LinkID)
	case "DeleteLinkForward":
		out.Changed, err = r.DeleteLinkForward(q.Host, q.LinkID)
	case "HomeLink":
		out.HomeLink, err = r.HomeLink()
	case "PutHomeLink":
		err = r.PutHomeLink(q.HomeLink)
	case "DeleteHomeLink":
		err = r.DeleteHomeLink()
	case "ClaimHomeLink":
		out.Changed, err = r.ClaimHomeLink(q.Label)
	case "SetHomeLinkState":
		err = r.SetHomeLinkState(q.Status)
	case "SetHomeLinkUnlinkPending":
		err = r.SetHomeLinkUnlinkPending(q.LinkID, q.On)
	case "RotateHomeLinkKey":
		err = r.RotateHomeLinkKey(q.HomeLink.ID, q.HomeLink.Token, q.HomeLink.RotatePending)
	case "ClearHomeLinkRotatePending":
		out.Changed, err = r.ClearHomeLinkRotatePending(q.LinkID, q.Seq)
	case "HomeLinkApps":
		out.HomeLinkApps, err = r.HomeLinkApps()
	case "HomeLinkAppByName":
		out.HomeLinkApp, err = r.HomeLinkAppByName(q.LinkID, q.Name)
	case "PutHomeLinkApp":
		err = r.PutHomeLinkApp(q.HomeLinkApp)
	case "DeleteHomeLinkApp":
		out.Changed, err = r.DeleteHomeLinkApp(q.Name)
	case "PutAccount":
		err = r.PutAccount(q.IdValue, q.Sqid, q.Name)
	case "DeleteAccount":
		err = r.DeleteAccount(q.Sqid)
	case "AccountBySqid":
		out.Number64, out.Text, err = r.AccountBySqid(q.Sqid)
	case "Accounts":
		out.Accounts, err = r.Accounts()
	case "ImportJournalHosts":
		out.Hosts, err = r.ImportJournalHosts()
	case "List":
		out.Routes, err = r.List()
	case "Get":
		out.Route, err = r.Get(q.Host)
	case "Delete":
		err = r.Delete(q.Host)
	case "Upsert":
		err = r.Upsert(q.TValue)
	case "UpsertUnlessRootfs":
		err = r.UpsertUnlessRootfs(q.TValue)
	case "SetHold":
		err = r.SetHold(q.Host, q.Status, q.Op)
	case "SetHoldIf":
		out.Changed, err = r.SetHoldIf(q.Host, q.Status, q.Op, q.ExpectOp)
	case "HandHold":
		out.Changed, err = r.HandHold(q.Host, q.Status, q.ToOp, q.FromOp)
	case "ReleaseHold":
		out.Changed, err = r.ReleaseHold(q.Host, q.Op)
	case "SetHoldIfSeq":
		out.Changed, err = r.SetHoldIfSeq(q.Host, q.Status, q.Op, q.ExpectOp, q.Pair)
	case "ReleaseHoldSeq":
		out.Changed, err = r.ReleaseHoldSeq(q.Host, q.Op, q.Pair)
	case "InstallLifetimeIf":
		out.Changed, err = r.InstallLifetimeIf(q.Host, q.ExpectPair, q.Pair)
	case "DeleteIfHold":
		out.Changed, err = r.DeleteIfHold(q.Host, q.Op)
	case "DeleteIfHoldWithTimers":
		out.Changed, err = r.DeleteIfHoldWithTimers(q.Host, q.Op)
	case "HoldRows":
		out.Routes, err = r.HoldRows()
	case "WithHoldsFrozen":
		err = r.WithHoldsFrozen(func(held []Route) error { return callback(remoteResponse{Callback: "holds", Held: held}) })
	case "SetAccount":
		err = r.SetAccount(q.Host, q.Account)
	case "SetChannel":
		err = r.SetChannel(q.Host, q.Channel)
	case "SetStatus":
		err = r.SetStatus(q.Host, q.Status)
	case "SetCaps":
		err = r.SetCaps(q.Host, q.From, q.To)
	case "SetDBPath":
		err = r.SetDBPath(q.Host, q.From, q.To)
	case "SetInstancePaths":
		err = r.SetInstancePaths(q.Host, q.FromDB, q.FromSock, q.ToDB, q.ToSock)
	case "SetBacking":
		err = r.SetBacking(q.Host, q.Backing)
	case "SetUnit":
		err = r.SetUnit(q.Host, q.Unit)
	case "SetReplication":
		err = r.SetReplication(q.Host, q.Class)
	case "SetUpstreams":
		err = r.SetUpstreams(q.Host, q.Addr, q.Addrs, q.Health)
	case "SetSteering":
		err = r.SetSteering(q.Host, q.Steering)
	case "SetPages":
		err = r.SetPages(q.Host, q.PagesOff)
	case "SetAssets":
		err = r.SetAssets(q.Host, q.AssetsOff, q.AssetGen)
	case "SetImageKeys":
		err = r.SetImageKeys(q.Host, q.ImageKeys)
	case "SetUpdateSettings":
		err = r.SetUpdateSettings(q.Host, q.UpdateSettings)
	case "SetPolicy":
		err = r.SetPolicy(q.Host, q.EgressAllow, q.Size, q.ProcessSizes, q.PolicyExpiresAt)
	case "SetBuildState":
		err = r.SetBuildState(q.Host, q.BuildState)
	case "SetReplicas":
		err = r.SetReplicas(q.Host, q.Replicas)
	case "SetReplica":
		err = r.SetReplica(q.Host, q.Replica)
	case "SetHA":
		err = r.SetHA(q.Host)
	case "SetFleetAssignment":
		err = r.SetFleetAssignment(q.Host, q.Assigned, q.Moved)
	case "SetGate":
		err = r.SetGate(q.Host, q.Hash, q.SignIn)
	case "SetRateLimit":
		err = r.SetRateLimit(q.Host, q.RateLimit)
	case "SetChannels":
		err = r.SetChannels(q.Hosts, q.Channel)
	case "SetEnvironment":
		err = r.SetEnvironment(q.Host, q.Env)
	case "SetTunnel":
		err = r.SetTunnel(q.Host, q.Tunnel)
	case "SetFleetBoxIf":
		out.Changed, err = r.SetFleetBoxIf(q.Host, q.Fleet, q.Label)
	case "PutForward":
		err = r.PutForward(q.TValue)
	case "DeleteForward":
		out.Changed, err = r.DeleteForward(q.Host)
	case "SetPlacement":
		err = r.SetPlacement(q.Host, q.Target)
	case "SetEnvironments":
		err = r.SetEnvironments(q.Hosts, q.Env)
	case "SetChannelsAndEnvironments":
		err = r.SetChannelsAndEnvironments(q.Hosts, q.Channel, q.Env)
	case "SetDNSStatus":
		err = r.SetDNSStatus(q.Host, q.Status, q.CheckedAt)
	case "SetCertExpiresAt":
		err = r.SetCertExpiresAt(q.Host, q.At)
	case "SetVersions":
		err = r.SetVersions(q.Host, q.Ver, q.Prev)
	case "SetGoodBuild":
		err = r.SetGoodBuild(q.Host, q.ExpectGood, q.NextGood)
	case "ReplaceReplicaAssignment":
		out.Changed, err = r.ReplaceReplicaAssignment(q.Observed, q.TValue)
	case "ClearReplicaAssignment":
		err = r.ClearReplicaAssignment(q.Observed, q.Host)
	case "DeleteReplicaAssignment":
		out.Changed, err = r.DeleteReplicaAssignment(q.Observed)
	case "SeedReplicaAssignment":
		err = r.SeedReplicaAssignment(q.Observed, q.ReplicaLife, q.Assignment)
	case "SetReplicaAssignment":
		err = r.SetReplicaAssignment(q.Host, q.ReplicaLife, q.Assignment, q.On)
	case "SeedStateless":
		err = r.SeedStateless(q.Observed, q.On)
	case "SetServingMode":
		err = r.SetServingMode(q.Host, q.Ver, q.On)
	case "SetServingVersion":
		err = r.SetServingVersion(q.Host, q.Ver)
	case "SetHibernate":
		err = r.SetHibernate(q.Host, q.On)
	case "SetNextDue":
		err = r.SetNextDue(q.Host, q.Due)
	case "ClearNextDueIf":
		err = r.ClearNextDueIf(q.Host, q.Due)
	case "AlwaysOnWorkers":
		out.Routes, err = r.AlwaysOnWorkers()
	case "ResidentInstances":
		out.Routes, err = r.ResidentInstances()
	case "SetSeed":
		err = r.SetSeed(q.Host, q.Seed)
	case "SetArgs":
		err = r.SetArgs(q.Host, q.Args)
	case "SetWorkerLimits":
		err = r.SetWorkerLimits(q.Host, q.Idle, q.MaxRun)
	case "SetProvisioned":
		err = r.SetProvisioned(q.Host, q.On)
	case "SetStatusNamed":
		err = r.SetStatusNamed(q.Host, q.On)
	case "DueInstances":
		out.Routes, err = r.DueInstances(q.Now)
	case "ListAliases":
		out.Aliases, err = r.ListAliases()
	case "UpsertAlias":
		err = r.UpsertAlias(q.A)
	case "DeleteAlias":
		err = r.DeleteAlias(q.Alias)
	case "SetAliasDNSStatus":
		err = r.SetAliasDNSStatus(q.Alias, q.Status, q.At)
	case "SetAliasCertExpiresAt":
		err = r.SetAliasCertExpiresAt(q.Alias, q.At)
	case "ListWildcardDomains":
		out.Wildcards, err = r.ListWildcardDomains()
	case "UpsertWildcardDomain":
		err = r.UpsertWildcardDomain(q.W)
	case "DeleteWildcardDomain":
		err = r.DeleteWildcardDomain(q.Host)
	case "ListRegional":
		out.Regional, err = r.ListRegional()
	case "ReplaceRegionalSet":
		err = r.ReplaceRegionalSet(q.Host, q.RDs)
	case "ListAccountNamespaces":
		out.StringMap, err = r.ListAccountNamespaces()
	case "SetAccountNamespaces":
		err = r.SetAccountNamespaces(q.Names)
	case "ListPaths", "UpsertPath", "DeletePath", "ApplyPaths", "PathsGeneration":
		err = r.dispatchRemotePaths(q, &out)
	case "Fingerprint":
		out.Text, err = r.Fingerprint()
	case "SnapshotFingerprint":
		out.Text, err = r.SnapshotFingerprint()
	case "SnapshotTo":
		err = r.SnapshotTo(q.Path)
	case "UpsertTimer":
		err = r.UpsertTimer(q.T)
	case "ReplaceTimers":
		err = r.ReplaceTimers(q.Host, q.Rows)
	case "GetTimer":
		out.Timer, err = r.GetTimer(q.Host, q.Name)
	case "DeleteTimer":
		err = r.DeleteTimer(q.Host, q.Name)
	case "DeleteTimerRegistration":
		err = r.DeleteTimerRegistration(q.Host, q.Name, q.Registration)
	case "TimersFor":
		out.Timers, err = r.TimersFor(q.Host)
	case "DueTimers":
		out.Timers, err = r.DueTimers(q.Now, q.Limit, q.ExcludeHosts)
	case "DueUnheldTimers":
		out.Timers, err = r.DueUnheldTimers(q.Now, q.Limit, q.ExcludeHosts)
	case "FireTimerNow":
		err = r.FireTimerNow(q.Host, q.Name, q.Now)
	case "MarkTimerFired":
		out.Changed, err = r.MarkTimerFired(q.Host, q.Name, q.Registration, q.At, q.Status, q.Ms, q.Attempts, q.NextAt, q.Due)
	case "SetTimerStatus":
		err = r.SetTimerStatus(q.Host, q.Name, q.Status)
	case "CountTimers":
		out.Number, err = r.CountTimers(q.Host, q.Kind)
	case "PruneTimers":
		out.Number, err = r.PruneTimers(q.Alive, q.DoneBefore)
	case "DeleteTimersExcept":
		out.Number, err = r.DeleteTimersExcept(q.Host, q.Kind, q.Keep)
	case "EarliestTimers":
		out.Times, err = r.EarliestTimers()
	default:
		out, err = r.dispatchRemoteMore(ctx, q)
	}
	return
}

// dispatchRemoteMore answers the methods added after dispatchRemote reached
// its code-health record (managed fleets 2c-lite Task 1, ruling F8), then
// hands the rest to the edge-rules methods.
func (r *Registry) dispatchRemoteMore(ctx context.Context, q remoteRequest) (out remoteResponse, err error) {
	switch q.Method {
	case "InsertRoute":
		err = r.InsertRoute(q.TValue)
	case "FleetChannelsHeld":
		out.StringMap, err = r.fleetChannelsHeldRemote()
	case "SetEgressAllowIf":
		out.Changed, err = r.SetEgressAllowIf(ctx, q.Host, q.ExpectEgressAllow, q.EgressAllow)
	default:
		err = r.dispatchRemoteEdgeRules(ctx, q, &out)
	}
	return
}
