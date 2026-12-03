package secassess

import (
	"regexp"
	"strconv"
	"strings"
)

// box_review.go is the pure core of the model-generated code review lane (W3 of
// the sandbox build, survey phase 5): a step of the box assessment in which a
// model reads a bounded selection of the project's files and writes a review.
//
// What it is, in one place.
//
//   - The review runs in its own box, the review box: a Vault box (Sealed on the
//     person's tick) made from a profile that links ONE secret, the provider's
//     model key, bound to the provider's host. The box never sees the key: its
//     environment holds a placeholder and the node's egress gateway swaps in the
//     real value for requests to that host only. The scan, run and fetch boxes
//     still carry no secret (rule B7).
//   - The files are never put in the review box as a tree and none of the
//     project's code runs there: the daemon reads the files on this machine,
//     redacts them, builds one request and puts that one file in the box. The box
//     runs one fixed program (curl) against the one host the key is bound to.
//   - The model's words are labelled model-generated, are kept apart from the
//     scanners' findings (they are never in findings.sarif and are never
//     imported as findings) and decide nothing. A comment that cites a file or a
//     line the model was not shown is dropped. There is no "clean" and no
//     "approved" from a model.
//   - Cost is counted as it is: a model that needs a key is paid (the provider
//     bills the key; Observer adds a dollar figure only when its price table
//     knows the model); a model the provider answers free of charge is free.
//
// The package does no I/O: the machine's facts come in as values and the cmd layer
// acts on the verdict.

// The review step.
const (
	// BoxReview: a model's review of a bounded selection of the files, in the review
	// box.
	BoxReview BoxStep = "review"
	// BoxInReviewBox: the review box (its profile links the model key; it holds the
	// request and nothing of the project's code runs in it).
	BoxInReviewBox BoxWhere = "review_box"
	// BoxTrustModel: a model wrote it. It is an opinion from a program that can be
	// wrong and that read untrusted text; nothing here takes its word for a verdict.
	BoxTrustModel BoxTrust = "model"
	// BoxStatusReviewed: the model answered and the daemon kept its answer, cleaned
	// and checked against the files it was shown. It says nothing about the code
	// being free of weaknesses.
	BoxStatusReviewed BoxStatus = "reviewed"
)

// Limits of the review.
const (
	// BoxReviewMinutes is the most the review box lives.
	BoxReviewMinutes = 10
	// BoxReviewProfilePrefix starts the name of a review profile: one per provider.
	BoxReviewProfilePrefix = "assess-review-"
	// BoxPlaceholderPrefix is what the node puts in a box's environment for a secret
	// bound to hosts. A key that does not start with it is a plain secret, whose real
	// value the box would hold, and the step does not run.
	BoxPlaceholderPrefix = "sandhold-ph-"
	// BoxReviewMaxBytes is the most file text one review sends, BoxReviewMaxFileBytes
	// the most of one file, BoxReviewMaxFiles the most files.
	BoxReviewMaxBytes     = 160 << 10
	BoxReviewMaxFileBytes = 24 << 10
	BoxReviewMaxFiles     = 60
	// BoxReviewMaxComments is the most comments kept; BoxReviewMaxReplyTokens the
	// reply cap asked of the model.
	BoxReviewMaxComments    = 30
	BoxReviewMaxReplyTokens = 3000
)

// BoxReviewModel is a model a provider offers, as a suggestion: a person may type
// another id of the same provider.
type BoxReviewModel struct {
	ID    string
	Label string
}

// BoxReviewProvider is a place a review's request goes: the host the key is bound
// to, the path of its OpenAI-compatible chat call, the secret's name (the
// environment variable the box reads) and the models it suggests.
type BoxReviewProvider struct {
	ID    string
	Title string
	Host  string
	// Base is the provider's API prefix on Host ("/v1"). The chat route is internal/llmwire's
	// (llmwire.Endpoint), joined by the caller that builds the review script, so this table
	// names no chat route of its own (tests/invariant TestOneOpenAICompatibleClient).
	Base string
	// Secret is the name of the org secret that holds the provider's key; it is also
	// the environment variable the review box reads.
	Secret string
	Models []BoxReviewModel
	// Free marks a provider whose models answer at no charge without a key. Such a
	// model answers only the client the provider ships (a plain request is refused),
	// so a review box cannot call it: the plan says so.
	Free bool
}

var boxReviewProviders = []BoxReviewProvider{
	{ //nolint:gosec // G101: the name of a secret, not a value
		ID: "nvidia", Title: "NVIDIA API catalog", Host: "integrate.api.nvidia.com", Base: "/v1", Secret: "NVIDIA_API_KEY",
		Models: []BoxReviewModel{
			{ID: "nvidia/nemotron-3-ultra-550b-a55b", Label: "Nemotron 3 Ultra"},
			{ID: "nvidia/nemotron-3.5-super-vl-120b-a12b", Label: "Nemotron 3.5 Super"},
			{ID: "nvidia/nemotron-3.5-lightning-30b-a3b", Label: "Nemotron 3.5 Lightning"},
		},
	},
	{ //nolint:gosec // G101: the name of a secret, not a value
		ID: "mistral", Title: "Mistral", Host: "api.mistral.ai", Base: "/v1", Secret: "MISTRAL_API_KEY",
		Models: []BoxReviewModel{{ID: "mistral-large-latest", Label: "Mistral Large"}, {ID: "mistral-small-latest", Label: "Mistral Small"}},
	},
	{ //nolint:gosec // G101: the name of a secret, not a value
		ID: "openai", Title: "OpenAI", Host: "api.openai.com", Base: "/v1", Secret: "OPENAI_API_KEY",
	},
	{ //nolint:gosec // G101: the name of a secret, not a value
		ID: "openrouter", Title: "OpenRouter", Host: "openrouter.ai", Base: "/api/v1", Secret: "OPENROUTER_API_KEY",
	},
	{ //nolint:gosec // G101: the name of a secret, not a value
		ID: "zen", Title: "OpenCode Zen (your key)", Host: "opencode.ai", Base: "/zen/v1", Secret: "OPENCODE_API_KEY",
	},
	{
		ID: "zen-free", Title: "OpenCode Zen free models", Host: "opencode.ai", Base: "/zen/v1", Free: true,
		Models: []BoxReviewModel{
			{ID: "big-pickle", Label: "Big Pickle"},
			{ID: "nemotron-3.5-lightning-free", Label: "Nemotron 3.5 Lightning"},
			{ID: "deepseek-v4.1-flash-free", Label: "DeepSeek V4.1 Flash"},
		},
	},
}

// BoxReviewProviders returns the provider table.
func BoxReviewProviders() []BoxReviewProvider {
	out := make([]BoxReviewProvider, len(boxReviewProviders))
	for i, p := range boxReviewProviders {
		p.Models = append([]BoxReviewModel(nil), p.Models...)
		out[i] = p
	}
	return out
}

// BoxReviewProviderByID returns a provider's row.
func BoxReviewProviderByID(id string) (BoxReviewProvider, bool) {
	for _, p := range BoxReviewProviders() {
		if p.ID == id {
			return p, true
		}
	}
	return BoxReviewProvider{}, false
}

// BoxReviewProfileName is the name of a provider's review profile.
func BoxReviewProfileName(providerID string) string { return BoxReviewProfilePrefix + providerID }

var (
	boxModelID   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/+-]{0,79}$`)
	boxSecretVar = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	boxHostName  = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
	boxURLPath   = regexp.MustCompile(`^/[A-Za-z0-9._~/-]{0,100}$`)
)

// BoxReviewChoice is a model a request names: its provider row and the model id.
type BoxReviewChoice struct {
	Provider BoxReviewProvider
	Model    string
}

// BoxParseReviewModel reads "provider:model" (the model id may hold colons and
// slashes: "openrouter:nvidia/nemotron-3-ultra-550b-a55b:free"). The second result
// is a closed refusal code, "" when the choice is a known provider and a plain
// model id.
func BoxParseReviewModel(s string) (BoxReviewChoice, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return BoxReviewChoice{}, BoxRefusalReviewNoModel
	}
	id, model, ok := strings.Cut(s, ":")
	if !ok {
		return BoxReviewChoice{}, BoxRefusalReviewBadModel
	}
	p, known := BoxReviewProviderByID(strings.ToLower(strings.TrimSpace(id)))
	model = strings.TrimSpace(model)
	if !known || !boxModelID.MatchString(model) {
		return BoxReviewChoice{}, BoxRefusalReviewBadModel
	}
	return BoxReviewChoice{Provider: p, Model: model}, ""
}

// Free says the model is answered at no charge: a provider's free models, and a
// model id a router marks with the ":free" tier suffix (a key is still needed for the
// router).
func (c BoxReviewChoice) Free() bool {
	return c.Provider.Free || strings.HasSuffix(strings.ToLower(c.Model), ":free")
}

// BoxReviewScript is the one program the review box runs: it checks that the key
// variable holds the node's placeholder (and not a real key), posts request.json to
// the provider's host with the variable as the bearer token, writes the answer to
// response.json and prints one line with the HTTP status and curl's exit status. It
// prints no body and never the variable's value. The second result is false when a
// name or path is not one a script may carry.
func BoxReviewScript(host, path, secretVar string) (string, bool) {
	if !boxHostName.MatchString(host) || !boxURLPath.MatchString(path) || !boxSecretVar.MatchString(secretVar) {
		return "", false
	}
	v := "${" + secretVar + "-}"
	return `cd "$1" || exit 125
case "` + v + `" in
  ` + BoxPlaceholderPrefix + `*) ;;
  '') echo "observer-review key=absent"; exit 126;;
  *) echo "observer-review key=not_placeholder"; exit 127;;
esac
code=$(curl -sS --proto '=https' --tlsv1.2 --connect-timeout 20 --max-time 280 --max-filesize 1048576 -o response.json -w '%{http_code}' ` +
		`-H 'Content-Type: application/json' -H "Authorization: Bearer ` + v + `" --data-binary @request.json 'https://` + host + path + `' 2>/dev/null)
rc=$?
echo "observer-review http=$code curl=$rc"
`, true
}

// BoxReviewScriptAnswer is what the script's one line says.
type BoxReviewScriptAnswer struct {
	// Key is "ok", "absent" or "not_placeholder".
	Key string
	// HTTP is the status the host answered (0 when none).
	HTTP int
	// Curl is curl's exit status (-1 when the line was not printed).
	Curl int
}

// BoxReviewReadScript reads the script's output and exit status. A script that did
// not print its line reads as curl -1.
func BoxReviewReadScript(out string, exit int) BoxReviewScriptAnswer {
	a := BoxReviewScriptAnswer{Key: "ok", Curl: -1}
	switch exit {
	case 126:
		a.Key = "absent"
		return a
	case 127:
		a.Key = "not_placeholder"
		return a
	}
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "observer-review http=") {
			continue
		}
		f := strings.Fields(strings.TrimPrefix(l, "observer-review "))
		for _, kv := range f {
			k, v, _ := strings.Cut(kv, "=")
			n, err := strconv.Atoi(v)
			if err != nil {
				continue
			}
			switch k {
			case "http":
				a.HTTP = n
			case "curl":
				a.Curl = n
			}
		}
	}
	return a
}

// BoxReviewReason maps what happened at the call to a closed reason for the step:
// "" when the host answered 200 and curl was content.
func BoxReviewReason(a BoxReviewScriptAnswer) string {
	switch {
	case a.Key == "absent":
		return "key_absent"
	case a.Key == "not_placeholder":
		return "key_not_placeholder"
	case a.Curl != 0:
		return "model_unreachable"
	}
	switch {
	case a.HTTP == 200:
		return ""
	case a.HTTP == 401 || a.HTTP == 403:
		return "model_key_refused"
	case a.HTTP == 429:
		return "model_rate_limited"
	case a.HTTP == 400 || a.HTTP == 404 || a.HTTP == 422:
		return "model_bad_request"
	case a.HTTP >= 500:
		return "model_unavailable"
	}
	return "model_unreadable"
}

// ---- the cost ----

// BoxReviewCost is what a review cost, counted as it is.
type BoxReviewCost struct {
	// Paid: the model needs a key, so the provider bills it. Free: the provider
	// answers it at no charge.
	Paid bool `json:"paid,omitempty"`
	Free bool `json:"free,omitempty"`
	// PromptTokens and CompletionTokens are what the provider reported (0 when it
	// reported none, as when a call was refused).
	PromptTokens     int64 `json:"prompt_tokens,omitempty"`
	CompletionTokens int64 `json:"completion_tokens,omitempty"`
	// Priced says USD is a figure from Observer's price table; it is false for a
	// model the table does not know, and no figure is then made up.
	Priced bool    `json:"priced,omitempty"`
	USD    float64 `json:"usd,omitempty"`
}

// BoxReviewCostWords says the cost in one sentence. A dollar figure is written only
// when usd says the developer's cost display shows dollars (T-204): under the
// token display the sentence says paid or free and the tokens, and no dollar.
func BoxReviewCostWords(provider string, c BoxReviewCost, usd bool) string {
	tokens := ""
	if c.PromptTokens > 0 || c.CompletionTokens > 0 {
		tokens = " " + strconv.FormatInt(c.PromptTokens, 10) + " prompt and " + strconv.FormatInt(c.CompletionTokens, 10) + " reply tokens."
	}
	switch {
	case c.Free:
		return "Free: " + provider + " charges nothing for this model." + tokens
	case !c.Paid:
		return "No charge is known: no model call was billed that Observer can tell."
	case c.Priced && usd:
		return "Paid: " + provider + " bills your key for this model." + tokens + " About " + boxUSD(c.USD) + " by Observer's price table."
	case c.PromptTokens == 0 && c.CompletionTokens == 0:
		return "Paid model: " + provider + " bills your key for the calls it answers. No token count came back, so no figure is counted."
	case c.Priced || !usd:
		return "Paid: " + provider + " bills your key for this model." + tokens
	}
	return "Paid: " + provider + " bills your key for this model." + tokens + " Observer's price table does not know the model, so it shows no dollar figure."
}

// boxUSD writes a dollar figure. It is reached only from the cost sentences above
// and below, and only when the caller says the developer display shows dollars.
func boxUSD(v float64) string { // no-bare-usd:allow
	switch {
	case v >= 0.01:
		return "$" + strconv.FormatFloat(v, 'f', 2, 64)
	case v > 0:
		return "$" + strconv.FormatFloat(v, 'f', 4, 64)
	}
	return "$0"
}

// BoxReviewPlanCost says what a plan expects a review to cost, before it runs: the
// model's kind (paid or free), the most input it sends, and a dollar ceiling only
// when a price is known (priced, perMillionIn, perMillionOut).
func BoxReviewPlanCost(c BoxReviewChoice, inputBytes int64, priced bool, perMillionIn, perMillionOut float64, usd bool) string {
	inTok := inputBytes/3 + 800
	upTo := "Up to about " + strconv.FormatInt(inTok, 10) + " prompt tokens and " + strconv.Itoa(BoxReviewMaxReplyTokens) + " reply tokens"
	switch {
	case c.Free():
		return "Free: " + c.Provider.Title + " charges nothing for this model."
	case !usd:
		return "Paid: " + c.Provider.Title + " bills your key. " + upTo + "."
	case priced:
		cost := float64(inTok)/1e6*perMillionIn + float64(BoxReviewMaxReplyTokens)/1e6*perMillionOut
		return "Paid: " + c.Provider.Title + " bills your key. " + upTo + ", at most about " + boxUSD(cost) + " by Observer's price table."
	}
	return "Paid: " + c.Provider.Title + " bills your key. " + upTo + ". Observer's price table does not know this model, so it shows no dollar figure."
}

// ---- the plan's facts and rules ----

// BoxReviewFact is what the node says about a provider's key and review profile.
type BoxReviewFact struct {
	// SecretExists says the org has a secret under the provider's name; SecretBound
	// says the box sees a placeholder for it; SecretHosts are the hosts it is bound
	// to.
	SecretExists bool
	SecretBound  bool
	SecretHosts  []string
	// Profile is the provider's review profile as the node shows it; Linked are the
	// names of the secrets it links.
	Profile BoxProfileFact
	Linked  []string
}

// The refusal codes of the review's rules.
const (
	BoxRefusalReviewNoModel      = "box_review_no_model"
	BoxRefusalReviewBadModel     = "box_review_bad_model"
	BoxRefusalReviewUnsupported  = "box_review_unsupported"
	BoxRefusalReviewKeyMissing   = "box_review_key_missing"
	BoxRefusalReviewKeyPlain     = "box_review_key_plain"
	BoxRefusalReviewKeyHosts     = "box_review_key_hosts"
	BoxRefusalReviewProfile      = "box_review_profile_missing"
	BoxRefusalReviewProfileWrong = "box_review_profile_wrong"
	BoxRefusalReviewConfirm      = "box_review_needs_confirm"
)

// BoxReviewGate is what the rules B14 to B16 decided: the choice and the names the
// run uses.
type BoxReviewGate struct {
	Choice  BoxReviewChoice
	Profile string
}

// boxCheckReview is rules B14 to B16, read when the review step will run:
//
//	B14 a model is named and is a known provider's: a free model that only the
//	    provider's own client can call is refused with a sentence
//	B15 the model's key is an org secret bound to the model's host (a plain secret
//	    would put the real key in the box; one bound elsewhere would not be swapped
//	    for this host)
//	B16 the provider's review profile exists, links that one secret and nothing
//	    else, reaches the model's host and is not open
//
// B17 (the person's tick that the selected files go to the host) is read with the
// launch's other ticks, in boxCheckLaunch.
func boxCheckReview(f BoxFacts, req BoxRequest) (BoxReviewGate, *BoxGate) {
	refuse := func(rule, code, reason string) (BoxReviewGate, *BoxGate) {
		g := boxRefuse(rule, code, reason, req)
		return BoxReviewGate{}, &g
	}
	choice, code := BoxParseReviewModel(req.ReviewModel)
	switch code {
	case BoxRefusalReviewNoModel:
		return refuse("B14", code, "Pick the model for the review: a provider and a model id, such as nvidia:nvidia/nemotron-3.5-lightning-30b-a3b. The model's key must be a SandHold secret bound to the provider's host.")
	case BoxRefusalReviewBadModel:
		return refuse("B14", code, "That is not a model Observer can send a review to. Write it as provider:model with one of the providers listed in the plan; the model id uses letters, digits and . _ : / + - only.")
	}
	p := choice.Provider
	if p.Free {
		return refuse("B14", BoxRefusalReviewUnsupported, p.Title+" answer only the client the provider ships, and a request made from a box is refused, so a review box cannot call them. Pick a model that needs a key, bound to its host in a SandHold secret.")
	}
	rf, known := f.Review[p.ID]
	switch {
	case !known || !rf.SecretExists:
		return refuse("B15", BoxRefusalReviewKeyMissing, "The node has no secret named "+p.Secret+". Add it in the SandHold portal (Secrets) with the value of your "+p.Title+" key, bound to "+p.Host+", then plan again.")
	case !rf.SecretBound:
		return refuse("B15", BoxRefusalReviewKeyPlain, "The secret "+p.Secret+" is a plain secret: a box that links it would hold the real key. Set it again bound to "+p.Host+", so the box sees only a placeholder.")
	case !boxHostIn(rf.SecretHosts, p.Host):
		return refuse("B15", BoxRefusalReviewKeyHosts, "The secret "+p.Secret+" is bound to "+boxJoin(rf.SecretHosts)+", not to "+p.Host+", so the node would not put the key in for requests to "+p.Host+". Set it again bound to "+p.Host+".")
	}
	name := BoxReviewProfileName(p.ID)
	switch {
	case !rf.Profile.Exists:
		return refuse("B16", BoxRefusalReviewProfile, "The sandbox profile \""+name+"\" does not exist on the node yet. Create it from this plan (it links "+p.Secret+" and reaches only "+p.Host+"), then plan again.")
	case len(rf.Linked) != 1 || rf.Linked[0] != p.Secret:
		return refuse("B16", BoxRefusalReviewProfileWrong, "The sandbox profile \""+name+"\" must link "+p.Secret+" and no other secret; it links "+boxLinked(rf.Linked)+". Fix it (Terminals, Sandboxes, Profiles), then plan again.")
	case rf.Profile.Network == "open" || !boxHostIn(rf.Profile.Hosts, p.Host) || len(rf.Profile.Hosts) != 1:
		return refuse("B16", BoxRefusalReviewProfileWrong, "The sandbox profile \""+name+"\" must reach only "+p.Host+"; a box from it reaches "+boxReach(rf.Profile)+". Fix it (Terminals, Sandboxes, Profiles), then plan again.")
	}
	return BoxReviewGate{Choice: choice, Profile: name}, nil
}

func boxJoin(h []string) string {
	if len(h) == 0 {
		return "no host"
	}
	return strings.Join(h, ", ")
}

func boxLinked(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	return strings.Join(l, ", ")
}

func boxReach(p BoxProfileFact) string {
	if p.Network == "open" {
		return "the whole internet"
	}
	return boxJoin(p.Hosts)
}

// BoxReviewProfileSpec is the review profile Observer offers for a provider: a
// Vault box that reaches the provider's host and links the provider's secret,
// nothing else (no package, no other host).
func BoxReviewProfileSpec(p BoxReviewProvider) (BoxProfileSpec, bool) {
	if p.Free || p.Secret == "" {
		return BoxProfileSpec{}, false
	}
	return BoxProfileSpec{
		Name: BoxReviewProfileName(p.ID), About: "Observer box assessment: model review, reaches " + p.Host + " only, key bound to it",
		Network: "limited", Allow: []string{p.Host}, Secrets: []string{p.Secret},
		CPU: "1", Memory: "1Gi", TimeoutSeconds: BoxReviewMinutes * 60,
	}, true
}

// BoxReviewLimits are the sentences every review carries about what a model's
// review is.
var BoxReviewLimits = []string{
	"A model wrote the review section. It can be wrong, can miss real weaknesses and can state things the files do not show; read each comment against the code.",
	"The model saw only the files listed in that section, cut to a size limit. It ran nothing and saw no other file.",
	"Its comments are opinions, not findings: they are not in findings.sarif, they are not imported as findings, and they close, approve or block nothing.",
}
