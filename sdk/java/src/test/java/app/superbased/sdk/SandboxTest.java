package app.superbased.sdk;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assumptions.assumeTrue;

import java.net.URLDecoder;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.ArrayList;
import java.util.Base64;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import org.junit.jupiter.api.Test;

/** sdk/contract/sandbox-cases.json through Sandbox against a stub node (and once online). */
@SuppressWarnings("unchecked")
class SandboxTest extends SdkTestBase {

  private static Map<String, Object> contract() throws Exception {
    assumeTrue(Files.exists(contractDir().resolve("sandbox-cases.json")), "sdk/contract is not present");
    return loadContract("sandbox-cases.json");
  }

  private static String s(Map<String, Object> m, String k) {
    Object v = m.get(k);
    return v instanceof String ? (String) v : null;
  }

  private static Sandbox.CreateOptions createOpts(Map<String, Object> a, Sandbox.CreateOptions o) {
    if (s(a, "profile") != null) o.profile(s(a, "profile"));
    if (s(a, "minIsolation") != null) o.minIsolation(s(a, "minIsolation"));
    if (s(a, "network") != null) o.network(s(a, "network"));
    if (a.get("ttl") instanceof Number) o.ttlSeconds(((Number) a.get("ttl")).intValue());
    if (s(a, "runId") != null) o.runId(s(a, "runId"));
    return o;
  }

  private static Sandbox.Limits limits(Object v) {
    if (!(v instanceof Map)) return null;
    Map<String, Object> m = (Map<String, Object>) v;
    Sandbox.Limits l = new Sandbox.Limits();
    if (m.get("wall_ms") instanceof Number) l.wallMs(((Number) m.get("wall_ms")).longValue());
    if (m.get("output_bytes") instanceof Number) l.outputBytes(((Number) m.get("output_bytes")).longValue());
    return l;
  }

  private static List<Sandbox.File> files(Object v) {
    List<Sandbox.File> out = new ArrayList<>();
    if (v instanceof List) {
      for (Object o : (List<Object>) v) {
        Map<String, Object> f = (Map<String, Object>) o;
        out.add(f.containsKey("bytes_b64") ? Sandbox.File.bytes(s(f, "path"), Base64.getDecoder().decode(s(f, "bytes_b64"))) : Sandbox.File.text(s(f, "path"), s(f, "content")));
      }
    }
    return out;
  }

  private static Sandbox.Command cmd(Map<String, Object> a) {
    if (a.get("argv") instanceof List) return Sandbox.Command.argv((List<String>) a.get("argv"));
    return Sandbox.Command.code(s(a, "code"), s(a, "runtime"));
  }

  private static Map<String, Object> runWire(Sandbox.RunResult r) {
    Map<String, Object> m = new LinkedHashMap<>();
    m.put("exit_code", r.exitCode);
    m.put("outcome", r.outcome);
    m.put("stdout", r.stdout);
    m.put("stderr", r.stderr);
    m.put("stdout_truncated", r.stdoutTruncated);
    m.put("stderr_truncated", r.stderrTruncated);
    m.put("granted", r.granted);
    m.put("used", r.used);
    m.put("exec_id", r.execId);
    m.put("detail", r.detail);
    return m;
  }

  private static Map<String, Object> boxWire(Sandbox.BoxInfo b) {
    Map<String, Object> m = new LinkedHashMap<>();
    m.put("id", b.id);
    m.put("profile", b.profile);
    m.put("isolation", b.isolation);
    m.put("network", b.network);
    m.put("expires_at", b.expiresAt);
    m.put("run_id", b.runId);
    m.put("backend", b.backend);
    return m;
  }

  /** Runs one case's call: {result | error, events}. */
  private static Map<String, Object> perform(Sandbox sb, Map<String, Object> call) {
    Map<String, Object> a = (Map<String, Object>) call.getOrDefault("args", Map.of());
    Map<String, Object> o = (Map<String, Object>) call.getOrDefault("options", Map.of());
    Map<String, Object> out = new LinkedHashMap<>();
    try {
      String box = s(call, "box");
      switch (s(call, "op")) {
        case "requestToken": {
          Sandbox.AppTokenRequest r = sb.requestAppToken(s(a, "name"));
          out.put("result", Map.of("app_id", r.appId, "token", r.token, "status", r.status));
          break;
        }
        case "status": {
          Map<String, Object> r = sb.status();
          Map<String, Object> m = new LinkedHashMap<>();
          for (String k : List.of("app_id", "status", "backend", "quota")) m.put(k, r.get(k));
          out.put("result", m);
          break;
        }
        case "create":
          out.put("result", boxWire(sb.create(createOpts(a, new Sandbox.CreateOptions())).info));
          break;
        case "writeFiles":
          out.put("result", Map.of("written", sb.box(box).writeFiles(files(a.get("files")))));
          break;
        case "readFile": {
          int max = a.get("max") instanceof Number ? ((Number) a.get("max")).intValue() : 0;
          Sandbox.FileContent f = sb.box(box).readFile(s(a, "path"), max);
          out.put("result", Map.of("content_b64", Base64.getEncoder().encodeToString(f.bytes()), "truncated", f.truncated));
          break;
        }
        case "run": {
          Sandbox.RunOptions ro = new Sandbox.RunOptions().limits(limits(o.get("limits")));
          if (Boolean.TRUE.equals(o.get("stream"))) {
            List<Object> evs = new ArrayList<>();
            Sandbox.RunResult r = sb.box(box).runStream(cmd(a), ro, ev -> evs.add(Map.of("type", ev.type, "data", ev.data)));
            out.put("events", evs);
            out.put("result", runWire(r));
          } else {
            out.put("result", runWire(sb.box(box).run(cmd(a), ro)));
          }
          break;
        }
        case "stop":
          out.put("result", Map.of("deleted", sb.box(box).stop()));
          break;
        case "runCode": {
          Sandbox.RunCodeOptions rc = new Sandbox.RunCodeOptions().runtime(s(a, "runtime")).limits(limits(a.get("limits")));
          if (a.get("files") != null) rc.files(files(a.get("files")));
          createOpts(a, rc.box());
          out.put("result", runWire(sb.runCode(s(a, "code"), rc)));
          break;
        }
        default:
          throw new AssertionError("unknown op " + s(call, "op"));
      }
    } catch (Sandbox.SandboxException e) {
      out.put("error", Map.of("code", e.code(), "status", e.status(), "message", e.getMessage()));
    }
    return out;
  }

  private static void answer(Stub stub, Map<String, Object> c) {
    Map<String, Object> req = (Map<String, Object>) c.get("request");
    Map<String, Object> resp = (Map<String, Object>) c.get("response");
    int status = ((Number) resp.get("status")).intValue();
    Object body;
    if (resp.get("ndjson") instanceof List) {
      StringBuilder sb = new StringBuilder();
      for (Object l : (List<Object>) resp.get("ndjson")) sb.append(Json.write(l)).append('\n');
      body = sb.toString().getBytes(StandardCharsets.UTF_8);
    } else if (resp.get("body") instanceof String) {
      body = ((String) resp.get("body")).getBytes(StandardCharsets.UTF_8);
    } else {
      body = resp.get("body");
    }
    Stub.Answer ans = new Stub.Answer(status, body, Map.of("Content-Type", "application/json"));
    stub.route(s(req, "method"), s(req, "path"), r -> ans);
  }

  private static Map<String, String> query(String q) {
    Map<String, String> m = new LinkedHashMap<>();
    for (String kv : q.split("&")) {
      if (kv.isEmpty()) continue;
      int i = kv.indexOf('=');
      m.put(URLDecoder.decode(kv.substring(0, i), StandardCharsets.UTF_8), URLDecoder.decode(kv.substring(i + 1), StandardCharsets.UTF_8));
    }
    return m;
  }

  @Test
  void contractCases() throws Exception {
    Map<String, Object> C = contract();
    String token = s(C, "token");
    for (Object o : (List<Object>) C.get("cases")) {
      Map<String, Object> c = (Map<String, Object>) o;
      String name = s(c, "name");
      try (Stub stub = new Stub()) {
        answer(stub, c);
        Map<String, Object> got = perform(Sandbox.local(stub.url, token), (Map<String, Object>) c.get("call"));
        Stub.Req r = stub.requests.get(0);
        Map<String, Object> want = (Map<String, Object>) c.get("request");
        assertEquals(s(want, "method"), r.method, name);
        assertEquals(s(want, "path"), r.bare(), name);
        if (want.get("query") != null) assertEquals(want.get("query"), query(r.query()), name);
        if (want.containsKey("body")) assertEquals(Json.canonical(want.get("body")), Json.canonical(r.body), name + ": body");
        else assertEquals(0, r.raw.length, name + ": no body");
        if (Boolean.TRUE.equals(want.get("no_auth"))) assertNull(r.headers.get("authorization"), name);
        else assertEquals("Bearer " + token, r.headers.get("authorization"), name);
        for (String h : List.of("origin", "referer", "sec-fetch-site", "sec-fetch-dest", "sec-fetch-user")) assertNull(r.headers.get(h), name + ": " + h);
        Map<String, Object> exp = (Map<String, Object>) c.get("expect");
        if (exp.containsKey("error")) {
          assertEquals(Json.canonical(exp.get("error")), Json.canonical(got.get("error")), name);
        } else {
          assertEquals(Json.canonical(exp.get("result")), Json.canonical(got.get("result")), name);
        }
        if (exp.containsKey("events")) assertEquals(Json.canonical(exp.get("events")), Json.canonical(got.get("events")), name);
      }
    }
  }

  @Test
  void onlineCreate() throws Exception {
    Map<String, Object> C = contract();
    Map<String, Object> on = (Map<String, Object>) C.get("online");
    Map<String, Object> c = null;
    for (Object o : (List<Object>) C.get("cases")) {
      if (s((Map<String, Object>) o, "name").equals(s(on, "case"))) c = (Map<String, Object>) o;
    }
    try (Stub stub = new Stub()) {
      Map<String, Object> resp = (Map<String, Object>) c.get("response");
      Stub.Answer ans = new Stub.Answer(((Number) resp.get("status")).intValue(), resp.get("body"), null);
      stub.route("POST", s(on, "path"), r -> ans);
      Map<String, Object> got = perform(Sandbox.online(stub.url, s(on, "api_key")), (Map<String, Object>) c.get("call"));
      assertEquals(Json.canonical(((Map<String, Object>) c.get("expect")).get("result")), Json.canonical(got.get("result")));
      assertEquals("Bearer " + s(on, "api_key"), stub.requests.get(0).headers.get("authorization"));
    }
  }

  @Test
  void refusesWithoutAToken() throws Exception {
    try (Stub stub = new Stub()) {
      Sandbox.SandboxException e = assertThrows(Sandbox.SandboxException.class, () -> Sandbox.local(stub.url, "").create(new Sandbox.CreateOptions()));
      assertEquals("unauthorized", e.code());
      assertEquals(0, stub.requests.size());
    }
  }
}
