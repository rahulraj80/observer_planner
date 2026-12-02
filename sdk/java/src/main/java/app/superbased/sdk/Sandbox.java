package app.superbased.sdk;

import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.net.URI;
import java.net.URLEncoder;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.time.Duration;
import java.util.ArrayList;
import java.util.Base64;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.function.Consumer;

/**
 * Sandboxes for your app (the SDK sandbox facility; the shared cases are
 * {@code sdk/contract/sandbox-cases.json}).
 *
 * <pre>{@code
 * Sandbox sb = Sandbox.local();
 * Sandbox.Box box = sb.create(new Sandbox.CreateOptions().profile("py-data"));
 * box.writeFiles(List.of(Sandbox.File.text("main.py", "print(6*7)")));
 * Sandbox.RunResult r = box.run(Sandbox.Command.argv("python3", "main.py"), new Sandbox.RunOptions());
 * box.runStream(Sandbox.Command.code("print(1)", null), new Sandbox.RunOptions(), ev -> {});
 * Sandbox.FileContent f = box.readFile("out.txt", 0);
 * box.stop();
 * Sandbox.RunResult one = sb.runCode("print(42)", new Sandbox.RunCodeOptions());
 * }</pre>
 *
 * <p>Backend-neutral: a box is an id, a profile a name kept on the backend,
 * isolation {@code process}, {@code container}, {@code userspace_kernel} or
 * {@code hw_vm}, the network {@code none} (the default) or {@code internet}.
 * The machine's node runs it on the SandHold node it is connected to; the
 * SandHold key never reaches the app.
 *
 * <p>Auth: locally, a node-issued app token ({@code sbat1_...}, scope
 * {@code sdk:sandbox}): ask for one with {@link #requestAppToken}, have a
 * person approve it on the Observer dashboard (Terminals &gt; Sandboxes &gt;
 * Apps), then pass it or set {@code SUPERBASED_APP_TOKEN}. Online, the
 * organization's {@code /v1/sdk/sandbox} with an SDK key holding
 * {@code sdk:sandbox}.
 */
public final class Sandbox {
  public static final int API_VERSION = 1;
  public static final String APP_TOKEN_ENV = "SUPERBASED_APP_TOKEN";
  public static final String LOCAL_PREFIX = "/api/sdk/sandbox";
  public static final String ONLINE_PREFIX = "/v1/sdk/sandbox";
  public static final String APP_TOKEN_PATH = "/api/sdk/app-token";
  public static final String SCOPE = "sdk:sandbox";
  static final String DEFAULT_NODE = "http://127.0.0.1:8081";

  /** A refused or failed sandbox call; status 0 for a stream's error event or a transport failure. */
  public static final class SandboxException extends RuntimeException {
    private static final long serialVersionUID = 1L;
    private final String code;
    private final int status;

    public SandboxException(String code, int status, String message) {
      super(message);
      this.code = code;
      this.status = status;
    }

    public String code() {
      return code;
    }

    public int status() {
      return status;
    }
  }

  /** What a box is asked for; an unset field is not sent. */
  public static final class CreateOptions {
    String profile;
    String minIsolation;
    String network;
    Integer ttlSeconds;
    String runId;

    public CreateOptions profile(String v) {
      profile = v;
      return this;
    }

    public CreateOptions minIsolation(String v) {
      minIsolation = v;
      return this;
    }

    public CreateOptions network(String v) {
      network = v;
      return this;
    }

    public CreateOptions ttlSeconds(int v) {
      ttlSeconds = v;
      return this;
    }

    public CreateOptions runId(String v) {
      runId = v;
      return this;
    }

    void into(Map<String, Object> m) {
      if (profile != null) m.put("profile", profile);
      if (minIsolation != null) m.put("min_isolation", minIsolation);
      if (network != null) m.put("network", network);
      if (ttlSeconds != null) m.put("ttl_seconds", ttlSeconds);
      if (runId != null) m.put("run_id", runId);
    }
  }

  /** The limits an app may lower; an unset one is not sent. */
  public static final class Limits {
    Long wallMs;
    Long outputBytes;

    public Limits wallMs(long v) {
      wallMs = v;
      return this;
    }

    public Limits outputBytes(long v) {
      outputBytes = v;
      return this;
    }

    Map<String, Object> wire() {
      Map<String, Object> m = new LinkedHashMap<>();
      if (wallMs != null) m.put("wall_ms", wallMs);
      if (outputBytes != null) m.put("output_bytes", outputBytes);
      return m.isEmpty() ? null : m;
    }
  }

  /** How a run goes. */
  public static final class RunOptions {
    Limits limits;

    public RunOptions limits(Limits v) {
      limits = v;
      return this;
    }
  }

  /** The one-shot run's options. */
  public static final class RunCodeOptions {
    final CreateOptions create = new CreateOptions();
    String runtime;
    List<File> files;
    Limits limits;

    public CreateOptions box() {
      return create;
    }

    public RunCodeOptions runtime(String v) {
      runtime = v;
      return this;
    }

    public RunCodeOptions files(List<File> v) {
      files = v;
      return this;
    }

    public RunCodeOptions limits(Limits v) {
      limits = v;
      return this;
    }
  }

  /** One file to write: text or bytes, at a path relative to the box's workspace. */
  public static final class File {
    final String path;
    final String text;
    final byte[] bytes;

    private File(String path, String text, byte[] bytes) {
      this.path = path;
      this.text = text;
      this.bytes = bytes;
    }

    public static File text(String path, String text) {
      return new File(path, text, null);
    }

    public static File bytes(String path, byte[] bytes) {
      return new File(path, null, bytes.clone());
    }

    Map<String, Object> wire() {
      Map<String, Object> m = new LinkedHashMap<>();
      m.put("path", path);
      if (bytes != null) m.put("content_b64", Base64.getEncoder().encodeToString(bytes));
      else m.put("content", text == null ? "" : text);
      return m;
    }
  }

  /** Argv, or code in a runtime (python, node, bash, sh; null is python). */
  public static final class Command {
    final List<String> argv;
    final String code;
    final String runtime;

    private Command(List<String> argv, String code, String runtime) {
      this.argv = argv;
      this.code = code;
      this.runtime = runtime;
    }

    public static Command argv(String... argv) {
      return new Command(List.of(argv), null, null);
    }

    public static Command argv(List<String> argv) {
      return new Command(List.copyOf(argv), null, null);
    }

    public static Command code(String code, String runtime) {
      return new Command(null, code, runtime);
    }
  }

  /** A box as the node created it. */
  public static final class BoxInfo {
    public final String id, profile, isolation, network, expiresAt, runId, backend;

    BoxInfo(Map<String, Object> m) {
      id = str(m, "id");
      profile = str(m, "profile");
      isolation = str(m, "isolation");
      network = str(m, "network");
      expiresAt = str(m, "expires_at");
      runId = str(m, "run_id");
      backend = str(m, "backend");
    }
  }

  /** What a run ended with. */
  public static final class RunResult {
    public final int exitCode;
    public final String outcome;
    public String stdout;
    public String stderr;
    public final boolean stdoutTruncated, stderrTruncated;
    public final Map<String, Long> granted, used;
    public final String execId, detail;

    RunResult(Map<String, Object> m) {
      exitCode = (int) num(m.get("exit_code"));
      outcome = str(m, "outcome");
      stdout = str(m, "stdout");
      stderr = str(m, "stderr");
      stdoutTruncated = Boolean.TRUE.equals(m.get("stdout_truncated"));
      stderrTruncated = Boolean.TRUE.equals(m.get("stderr_truncated"));
      granted = nums(m.get("granted"));
      used = nums(m.get("used"));
      execId = str(m, "exec_id");
      detail = str(m, "detail");
    }
  }

  /** One event of a streamed run: stdout, stderr or exit (with the result). */
  public static final class RunEvent {
    public final String type;
    public final String data;
    public final RunResult result;

    RunEvent(String type, String data, RunResult result) {
      this.type = type;
      this.data = data;
      this.result = result;
    }
  }

  /** What a file read gives back. */
  public static final class FileContent {
    private final byte[] data;
    public final boolean truncated;

    FileContent(byte[] data, boolean truncated) {
      this.data = data;
      this.truncated = truncated;
    }

    public byte[] bytes() {
      return data.clone();
    }

    public String text() {
      return new String(data, StandardCharsets.UTF_8);
    }
  }

  /** A pending app token, shown once. */
  public static final class AppTokenRequest {
    public final String appId, token, status;

    AppTokenRequest(Map<String, Object> m) {
      appId = str(m, "app_id");
      token = str(m, "token");
      status = str(m, "status");
    }
  }

  // -- the client ----------------------------------------------------------

  private final boolean online;
  private final String nodeUrl;
  private final String appToken;
  private final String orgUrl;
  private final String apiKey;
  private final Duration timeout;
  private final HttpClient http;

  private Sandbox(boolean online, String nodeUrl, String appToken, String orgUrl, String apiKey, Duration timeout) {
    this.online = online;
    this.nodeUrl = nodeUrl;
    this.appToken = appToken;
    this.orgUrl = orgUrl;
    this.apiKey = apiKey;
    this.timeout = timeout == null ? Duration.ofMinutes(2) : timeout;
    this.http = HttpClient.newBuilder().followRedirects(HttpClient.Redirect.NEVER).connectTimeout(Duration.ofSeconds(10)).build();
  }

  /** The machine's node, the token from {@code SUPERBASED_APP_TOKEN}. */
  public static Sandbox local() {
    return new Sandbox(false, null, null, null, null, null);
  }

  /** A node and token (null: from the environment). */
  public static Sandbox local(String nodeUrl, String appToken) {
    return new Sandbox(false, nodeUrl, appToken, null, null, null);
  }

  /** The organization (null: SUPERBASED_ORG_URL and SUPERBASED_API_KEY). */
  public static Sandbox online(String orgUrl, String apiKey) {
    return new Sandbox(true, null, null, orgUrl, apiKey, null);
  }

  private static String env(String k) {
    String v = System.getenv(k);
    return v == null ? "" : v.trim();
  }

  private static String trimSlash(String s) {
    return s.replaceAll("/+$", "");
  }

  private String node() {
    String n = nodeUrl != null && !nodeUrl.isEmpty() ? nodeUrl : env("SUPERBASED_NODE_URL");
    return trimSlash(n.isEmpty() ? DEFAULT_NODE : n);
  }

  private String base() {
    if (!online) return node();
    String o = orgUrl != null ? orgUrl : env("SUPERBASED_ORG_URL");
    if (o.isEmpty() || auth().isEmpty()) {
      throw new SandboxException("no_target", 0, "Online sandboxes need SUPERBASED_ORG_URL and an SDK key with the sdk:sandbox scope.");
    }
    return trimSlash(o);
  }

  private String auth() {
    if (online) return apiKey != null ? apiKey : env("SUPERBASED_API_KEY");
    return appToken != null ? appToken : env(APP_TOKEN_ENV);
  }

  private String p(String path) {
    return (online ? ONLINE_PREFIX : LOCAL_PREFIX) + path;
  }

  private HttpResponse<InputStream> send(String method, String url, Object body, boolean withAuth, boolean bounded) {
    HttpRequest.Builder b = HttpRequest.newBuilder(URI.create(url)).header("Accept", "application/json");
    if (bounded) b.timeout(timeout);
    if (withAuth) {
      String a = auth();
      if (a.isEmpty()) {
        throw new SandboxException("unauthorized", 0, "This call needs an app token: ask for one with requestAppToken and set " + APP_TOKEN_ENV + " once a person approved it.");
      }
      b.header("Authorization", "Bearer " + a);
    }
    if (body != null) {
      b.header("Content-Type", "application/json");
      b.method(method, HttpRequest.BodyPublishers.ofString(Json.write(body)));
    } else {
      b.method(method, HttpRequest.BodyPublishers.noBody());
    }
    HttpResponse<InputStream> resp;
    try {
      resp = http.send(b.build(), HttpResponse.BodyHandlers.ofInputStream());
    } catch (IOException e) {
      throw new SandboxException("transport", 0, "The sandbox call did not get an answer: " + e.getMessage());
    } catch (InterruptedException e) {
      Thread.currentThread().interrupt();
      throw new SandboxException("transport", 0, "The sandbox call was interrupted.");
    }
    int s = resp.statusCode();
    if (s < 200 || s >= 300) {
      String text;
      try (InputStream in = resp.body()) {
        text = new String(in.readNBytes(1 << 20), StandardCharsets.UTF_8);
      } catch (IOException e) {
        text = "";
      }
      throw answerError(s, text);
    }
    return resp;
  }

  @SuppressWarnings("unchecked")
  static SandboxException answerError(int status, String text) {
    try {
      Object o = Json.parse(text);
      if (o instanceof Map && ((Map<String, Object>) o).get("error") instanceof String) {
        Map<String, Object> m = (Map<String, Object>) o;
        return new SandboxException((String) m.get("error"), status, str(m, "message"));
      }
    } catch (IllegalArgumentException e) {
      // not the envelope
    }
    String t = text.trim();
    return new SandboxException("http_" + status, status, t.length() > 500 ? t.substring(0, 500) : t);
  }

  @SuppressWarnings("unchecked")
  private Map<String, Object> json(String method, String url, Object body, boolean withAuth, boolean bounded) {
    HttpResponse<InputStream> resp = send(method, url, body, withAuth, bounded);
    try (InputStream in = resp.body()) {
      Object o = Json.parse(new String(in.readAllBytes(), StandardCharsets.UTF_8));
      return o instanceof Map ? (Map<String, Object>) o : Map.of();
    } catch (IOException e) {
      throw new SandboxException("transport", 0, "The sandbox answer was cut off: " + e.getMessage());
    } catch (IllegalArgumentException e) {
      throw new SandboxException("bad_answer", resp.statusCode(), "The sandbox answer is not JSON.");
    }
  }

  /** Asks the machine for an app token (shown once; a person approves it on the dashboard). */
  public AppTokenRequest requestAppToken(String name) {
    Map<String, Object> body = new LinkedHashMap<>();
    body.put("name", name);
    body.put("scopes", List.of(SCOPE));
    return new AppTokenRequest(json("POST", node() + APP_TOKEN_PATH, body, false, true));
  }

  /** Where this app stands: its status, quota and usage. */
  public Map<String, Object> status() {
    return json("GET", base() + p("/status"), null, true, true);
  }

  /** Creates a box. */
  @SuppressWarnings("unchecked")
  public Box create(CreateOptions o) {
    Map<String, Object> body = new LinkedHashMap<>();
    if (o != null) o.into(body);
    Map<String, Object> m = json("POST", base() + p("/boxes"), body, true, true);
    Object b = m.get("box");
    return new Box(new BoxInfo(b instanceof Map ? (Map<String, Object>) b : Map.of()));
  }

  /** A handle on a box created earlier. */
  public Box box(String id) {
    return new Box(new BoxInfo(Map.of("id", id)));
  }

  /** Runs one piece of code in a one-shot box (created, used and deleted by the node). */
  public RunResult runCode(String code, RunCodeOptions o) {
    Map<String, Object> body = new LinkedHashMap<>();
    body.put("code", code);
    if (o != null) {
      if (o.runtime != null) body.put("runtime", o.runtime);
      o.create.into(body);
      if (o.files != null && !o.files.isEmpty()) body.put("files", filesWire(o.files));
      Map<String, Object> l = o.limits == null ? null : o.limits.wire();
      if (l != null) body.put("limits", l);
    }
    return result(json("POST", base() + p("/run"), body, true, false));
  }

  private static List<Object> filesWire(List<File> files) {
    List<Object> out = new ArrayList<>();
    for (File f : files) out.add(f.wire());
    return out;
  }

  @SuppressWarnings("unchecked")
  private static RunResult result(Map<String, Object> m) {
    Object r = m.get("result");
    return new RunResult(r instanceof Map ? (Map<String, Object>) r : Map.of());
  }

  /** A box: write files, run, read files, stop. */
  public final class Box {
    public final BoxInfo info;

    Box(BoxInfo info) {
      this.info = info;
    }

    public String id() {
      return info.id;
    }

    private String url(String rest) {
      return base() + p("/boxes/" + URLEncoder.encode(info.id, StandardCharsets.UTF_8).replace("+", "%20") + rest);
    }

    /** Writes files into the box's workspace; answers how many. */
    public int writeFiles(List<File> files) {
      Map<String, Object> body = new LinkedHashMap<>();
      body.put("files", filesWire(files));
      return (int) num(json("PUT", url("/files"), body, true, true).get("written"));
    }

    /** Reads a file out of the box (at most max bytes; 0 is the node's default). */
    public FileContent readFile(String path, int max) {
      String q = "?path=" + URLEncoder.encode(path, StandardCharsets.UTF_8);
      if (max > 0) q += "&max=" + max;
      Map<String, Object> m = json("GET", url("/files" + q), null, true, true);
      byte[] data;
      try {
        data = Base64.getDecoder().decode(str(m, "content_b64"));
      } catch (IllegalArgumentException e) {
        throw new SandboxException("bad_answer", 0, "The file's content is not base64.");
      }
      return new FileContent(data, Boolean.TRUE.equals(m.get("truncated")));
    }

    private Map<String, Object> execBody(Command cmd, RunOptions o, boolean stream) {
      Map<String, Object> m = new LinkedHashMap<>();
      if (cmd.argv != null) {
        m.put("argv", cmd.argv);
      } else {
        m.put("code", cmd.code);
        if (cmd.runtime != null) m.put("runtime", cmd.runtime);
      }
      if (stream) m.put("stream", true);
      Map<String, Object> l = o == null || o.limits == null ? null : o.limits.wire();
      if (l != null) m.put("limits", l);
      return m;
    }

    /** Runs a command or code; answers the whole result. */
    public RunResult run(Command cmd, RunOptions o) {
      return result(json("POST", url("/exec"), execBody(cmd, o, false), true, false));
    }

    /** Runs a command or code, giving each event to fn as it comes; answers the result. */
    @SuppressWarnings("unchecked")
    public RunResult runStream(Command cmd, RunOptions o, Consumer<RunEvent> fn) {
      HttpResponse<InputStream> resp = send("POST", url("/exec"), execBody(cmd, o, true), true, false);
      StringBuilder out = new StringBuilder();
      StringBuilder err = new StringBuilder();
      try (BufferedReader rd = new BufferedReader(new InputStreamReader(resp.body(), StandardCharsets.UTF_8))) {
        String line;
        while ((line = rd.readLine()) != null) {
          line = line.trim();
          if (line.isEmpty()) continue;
          Map<String, Object> ev;
          try {
            ev = (Map<String, Object>) Json.parse(line);
          } catch (IllegalArgumentException | ClassCastException e) {
            throw new SandboxException("bad_answer", 0, "A stream line is not JSON.");
          }
          String type = str(ev, "type");
          switch (type) {
            case "stdout":
            case "stderr":
              (type.equals("stdout") ? out : err).append(str(ev, "data"));
              if (fn != null) fn.accept(new RunEvent(type, str(ev, "data"), null));
              break;
            case "exit": {
              Object r = ev.get("result");
              RunResult res = new RunResult(r instanceof Map ? (Map<String, Object>) r : Map.of());
              if (res.stdout.isEmpty()) res.stdout = out.toString();
              if (res.stderr.isEmpty()) res.stderr = err.toString();
              if (fn != null) fn.accept(new RunEvent("exit", "", res));
              return res;
            }
            case "error": {
              String code = str(ev, "error");
              throw new SandboxException(code.isEmpty() ? "error" : code, 0, str(ev, "message"));
            }
            default:
              break;
          }
        }
      } catch (IOException e) {
        throw new SandboxException("transport", 0, "The run's stream broke: " + e.getMessage());
      }
      throw new SandboxException("stream_ended", 0, "The run's stream ended before its exit.");
    }

    /** Deletes the box. */
    public boolean stop() {
      return Boolean.TRUE.equals(json("DELETE", url(""), null, true, true).get("deleted"));
    }
  }

  // -- helpers -------------------------------------------------------------

  static String str(Map<String, Object> m, String k) {
    Object v = m.get(k);
    return v instanceof String ? (String) v : "";
  }

  static double num(Object v) {
    return v instanceof Number ? ((Number) v).doubleValue() : 0;
  }

  static Map<String, Long> nums(Object v) {
    Map<String, Long> out = new LinkedHashMap<>();
    if (v instanceof Map) {
      for (Map.Entry<?, ?> e : ((Map<?, ?>) v).entrySet()) {
        if (e.getValue() instanceof Number) out.put(String.valueOf(e.getKey()), ((Number) e.getValue()).longValue());
      }
    }
    return Collections.unmodifiableMap(out);
  }
}
