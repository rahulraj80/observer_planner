package dashapi

import "context"

// Box is the seam the security assessments' box kind (W2 of the sandbox build)
// reaches the machine through: the facts a plan needs, the one function that does
// everything that touches a hosted box and the engines on this machine, the
// cleanup of a run's boxes, and the offer of the two profiles. cmd builds it
// (cmd/observer/security_assess_box_wire.go); the dashboard package keeps no
// network code of its own and the types here are plain values, so the dashboard
// and this package need not import the module's packages.
//
// A nil Options.Box (a build without the security module or without the SandHold
// driver, or a dashboard that was not wired) reads as "this machine cannot run a
// box assessment": the plan says so and no run starts.
type Box struct {
	// Ctx is the daemon-lifetime context a run's job runs under.
	Ctx context.Context
	// Facts reads the machine's plain facts for a plan.
	Facts func(ctx context.Context, q BoxQuery) BoxFacts
	// Run does a whole assessment: it makes the boxes, puts the files and the
	// engines in, runs the steps, reads the results back and deletes every box it
	// made before it returns (on a context of its own when ctx ended).
	Run func(ctx context.Context, in BoxRunIn, h BoxRunHooks) BoxRunOut
	// Cleanup deletes any box a run may have left (the restart pass); nil error
	// means none is left.
	Cleanup func(ctx context.Context, runID string) error
	// OfferProfiles creates the scan and run profiles that do not exist on the
	// node yet. It is a person's action only.
	OfferProfiles func(ctx context.Context) ([]BoxProfileResult, error)
	// OfferReviewProfile creates the review profile of one provider (the profile
	// that links the provider's model key, bound to its host) when it does not
	// exist yet. It is a person's action only (R-165: it links a secret).
	OfferReviewProfile func(ctx context.Context, provider string) (BoxProfileResult, error)
	// StartToken names a process's start, as LLMRT's does.
	StartToken func(pid int) (string, bool)
}

// BoxQuery is what a plan asks the facts about.
type BoxQuery struct {
	// Root is the project's folder ("" when it is not known).
	Root string
	// RepoURL names a repository source ("" for the folder).
	RepoURL string
	// Subdir is a folder inside Root the run uses as its root ("" is the whole of Root).
	Subdir string
}

// BoxEngine says whether a step's program can be used now.
type BoxEngine struct {
	Available bool
	Code      string
	Reason    string
}

// BoxProfile is what the node says about a profile.
type BoxProfile struct {
	Exists    bool
	MemoryMiB int
	Network   string
	// Hosts are the hosts a limited network reaches (its allow list).
	Hosts []string
	// Secrets counts the secrets the profile links; Linked are their names.
	Secrets int
	Linked  []string
}

// BoxReviewFact is what the node says about one provider's model key and its
// review profile (W3). The key's value is never read: only its name, the hosts it
// is bound to and whether a box sees a placeholder for it.
type BoxReviewFact struct {
	SecretExists bool
	SecretBound  bool
	SecretHosts  []string
	Profile      BoxProfile
}

// BoxFacts are the machine's facts for a plan.
type BoxFacts struct {
	Connected bool
	Node      string
	// Engines are keyed by step id.
	Engines                                  map[string]BoxEngine
	Scan, Run, Fetch                         BoxProfile
	SealedOffered                            bool
	PlanMemoryMiB                            int
	MaxRunMinutes, DailyMinutes, UsedMinutes int
	ManifestCount                            int
	ManifestBytes                            int64
	ManifestExcluded                         int
	ManifestRefused                          string
	ScopeKey                                 string
	// RemoteCloneAllowed: the SandHold row offers remote_clone and this machine's
	// settings let a box clone a repository; RepoHostListed: the plan's repository
	// host is one the settings list.
	RemoteCloneAllowed bool
	RepoHostListed     bool
	// Review are the facts about each review provider, by provider id.
	Review map[string]BoxReviewFact
	// GoModules: the project's folder (or the folder inside it) is a Go project whose
	// tests fetch modules (secassess.BoxGoNeedsModules); false for a repository.
	GoModules bool
}

// BoxRunIn is one assessment to run.
type BoxRunIn struct {
	RunID string
	// Root is the project's folder; Subdir a folder inside it the run uses as its root ("" is
	// all of Root).
	Root        string
	Subdir      string
	Steps       []string
	Sealed      bool
	TestCommand string
	AppStart    string
	AppPort     int
	AppPath     string
	RepoURL     string
	Commit      string
	// ReviewModel is the review step's model as "provider:model".
	ReviewModel string
	// Nonce names this run's samples.
	Nonce string
	// NoExtraHosts: the extra hosts are off for this run (the person's choice or the
	// setting); every box reaches only its strict list.
	NoExtraHosts bool
}

// BoxFinding is one finding a step reported, as the box said it.
type BoxFinding struct {
	Step    string
	Engine  string
	RuleID  string
	Level   string
	Message string
	Path    string
	Line    int
	EndLine int
	CWE     []string
}

// BoxStepRaw is one step as the box or an engine reported it.
type BoxStepRaw struct {
	Step                    string
	Ran                     bool
	NotRunReason            string
	EngineOutcome           string
	EngineReason            string
	EngineCanary            bool
	Findings                []BoxFinding
	Engine, Version, Digest string
	Files, Seconds          int
	Notes                   []string
	Exit                    int
	HasExit                 bool
	Evidence                []string
	// Review is the model review step's answer (nil for every other step).
	Review *BoxReview
}

// BoxReviewComment is one comment a model made, as it said it.
type BoxReviewComment struct {
	Path     string
	Line     int
	Severity string
	Text     string
}

// BoxReviewSeen is a file the model was shown.
type BoxReviewSeen struct {
	Path  string
	Lines int
}

// BoxReview is what the review step returns: the model's reply read as data, the
// files it was shown and what the call cost in tokens. Price is added by the
// dashboard (the machine's price table); whether the model is paid or free is the
// runner's word, from the provider.
type BoxReview struct {
	Provider, Host, Model, Served string
	Summary                       string
	Unstructured                  bool
	Comments                      []BoxReviewComment
	Seen                          []BoxReviewSeen
	Skipped                       map[string]int
	Bytes                         int64
	Redacted                      int
	Truncated                     bool
	HTTP                          int
	Paid, Free                    bool
	PromptTokens                  int64
	CompletionTokens              int64
	// KeyIsPlaceholder: the review box held the node's placeholder, not a key.
	KeyIsPlaceholder bool
	// HostMessage is a short excerpt of the host's error body when it refused the
	// request (made by secassess.BoxReviewHostMessage: the key and the placeholder are
	// already replaced); "" when the host answered or said nothing.
	HostMessage string
}

// BoxWitness is the closed facts of SandHold's report of a box.
type BoxWitness struct {
	Box       string
	Isolation string
	Network   string
	Refused   int
	// Swapped is how many requests the node's egress gateway put a bound secret's
	// real value in for its placeholder (the review box's key).
	Swapped   int
	OOM       bool
	Read      bool
	Described string
}

// BoxRunHooks are what Run calls as it goes.
type BoxRunHooks struct {
	Start  func(step string)
	Done   func(raw BoxStepRaw)
	Upload func(files int, bytes int64, excluded int)
	Boxes  func(isolation string)
}

// BoxRunOut is what Run returns.
type BoxRunOut struct {
	Witness     []BoxWitness
	WitnessJSON map[string][]byte
	// StopWhy is "" when every step was tried, else "cancelled",
	// "daemon_stopped" or "box_failed".
	StopWhy   string
	BoxesGone bool
	// RefRoot is a folder holding this machine's copy of a fetched repository (the
	// reference check reads it); the caller removes it once the check is done. ""
	// for a run on the project's own folder.
	RefRoot string
	// ExtraHosts are the extra hosts the run's boxes were allowed to reach
	// (secassess.BoxExtraHosts), for the report.
	ExtraHosts []string
}

// BoxProfileResult is the outcome of offering one profile.
type BoxProfileResult struct {
	Name string `json:"name"`
	// Created is true when it was made now; Existed when it was there already;
	// Problem is a sentence when it could not be made (a plan limit, for one).
	Created bool   `json:"created"`
	Existed bool   `json:"existed"`
	Problem string `json:"problem,omitempty"`
	// Left are the hosts the profile does not reach because the organization's
	// network list does not allow them (the profile was made without them).
	Left []string `json:"left,omitempty"`
	// Added are the extra hosts added now to a profile that was already there (made
	// before the organization's network list allowed them); Updated says it was saved.
	Added   []string `json:"added,omitempty"`
	Updated bool     `json:"updated,omitempty"`
}
