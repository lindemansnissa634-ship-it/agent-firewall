# 🔥 Agent Firewall

**Runtime governance for multi-agent systems.**

Budgets, policies, and circuit breakers for LLM agent workflows.  
One env var. Zero SDK changes. Single Go binary.

---

> *"I run 6 AI agents as my team. Two got stuck in an infinite loop arguing over JSON formatting. $47 in API calls. While I slept."*

Agent Firewall is an open-source Go reverse proxy that sits between your agents and the LLM API. It detects runaway behavior and **physically cuts the connection** before your wallet bleeds out.

## ✨ Core Features

```
┌─────────────────────────────────────────────────────────────┐
│                     YOUR AGENTS                              │
│  (LangGraph · CrewAI · AutoGen · Custom)                     │
└──────────────────────┬──────────────────────────────────────┘
                       │ OPENAI_BASE_URL=http://localhost:8080/v1
                       ▼
┌─────────────────────────────────────────────────────────────┐
│                   AGENT FIREWALL                             │
│                                                              │
│  ┌──────────────┐  ┌──────────────┐  ┌──────────────┐       │
│  │ Budget Guard  │  │Policy Engine │  │Circuit Breaker│      │
│  │              │  │              │  │               │      │
│  │ • Per-session │  │ • Max rounds │  │ • Auto-halt   │      │
│  │   cost limits │  │ • Max depth  │  │ • Isolation   │      │
│  │ • Token quotas│  │ • Loop detect│  │ • Audit trail │      │
│  │ • Rate limits │  │ • Token vel. │  │ • Webhooks    │      │
│  └──────────────┘  └──────────────┘  └──────────────┘       │
│                                                              │
│  ┌──────────────────────────────────────────────────────┐   │
│  │              Prometheus Metrics + Alerts              │   │
│  └──────────────────────────────────────────────────────┘   │
└──────────────────────┬──────────────────────────────────────┘
                       │
                       ▼
┌─────────────────────────────────────────────────────────────┐
│              LLM API (OpenAI / Anthropic / etc.)             │
└─────────────────────────────────────────────────────────────┘
```

### 🛡️ Budget Guard
Per-session and per-workflow cost limits. Exceeds $2? Connection killed. No more surprise bills.

### 📋 Policy Engine
- **Max rounds**: Cap agent conversation turns (default: 10)
- **Max depth**: Limit agent nesting depth (default: 4)
- **Loop detection**: Detects A→B→A→B cycles via call graph analysis
- **Token velocity**: z-score monitoring — triggers when token burn rate exceeds 3σ

### ⚡ Circuit Breaker
When policies trip, the session is **isolated immediately**. No more tokens flow. Clear error returned to the calling agent with the specific reason.

### 📊 Audit & Alerts
- Structured JSON logs for every decision
- Prometheus metrics on `:9090`
- Slack/Discord webhook alerts on circuit breaker trips

## 🚀 Quick Start

### Option 1: Docker (recommended)

```bash
git clone https://github.com/agentfirewall/agent-firewall.git
cd agent-firewall
docker compose up -d
```

### Option 2: Go binary

```bash
go install github.com/agentfirewall/agent-firewall/cmd/agent-firewall@latest
agent-firewall
```

### Connect your agents

Change **one env var** — no code changes needed:

```bash
# Before
export OPENAI_BASE_URL=https://api.openai.com/v1

# After
export OPENAI_BASE_URL=http://localhost:8080/v1
```

That's it. Agent Firewall proxies all requests, enforces policies, and forwards to the real API.

## ⚙️ Configuration

All via environment variables:

| Variable | Default | Description |
|----------|---------|-------------|
| `AFW_LISTEN` | `:8080` | Proxy listen address |
| `AFW_METRICS_ADDR` | `:9090` | Prometheus metrics address |
| `AFW_UPSTREAM` | `https://api.openai.com` | Upstream LLM API |
| `AFW_BUDGET_USD` | `2.00` | Per-session budget limit (USD) |
| `AFW_MAX_ROUNDS` | `10` | Max conversation rounds per session |
| `AFW_MAX_DEPTH` | `4` | Max agent nesting depth |
| `AFW_TOKEN_RATE_SIGMA` | `3.0` | Token velocity z-score threshold |
| `AFW_ALERT_WEBHOOK` | _(empty)_ | Slack/Discord webhook URL for alerts |
| `OPENAI_API_KEY` | _(required)_ | Your LLM API key (passed through) |

## 🔌 Framework Support

Works with **any framework** that uses the OpenAI-compatible API format:

| Framework | Integration | Effort |
|-----------|-------------|--------|
| **LangGraph** | Set `base_url` on ChatOpenAI | 1 line |
| **CrewAI** | Set `OPENAI_BASE_URL` env | 0 lines |
| **AutoGen** | Set `base_url` in config | 1 line |
| **LangChain** | Set `openai_api_base` | 1 line |
| **Custom** | Point HTTP client at proxy | 1 line |

### LangGraph Example

```python
from langchain_openai import ChatOpenAI

llm = ChatOpenAI(
    model="gpt-4o",
    base_url="http://localhost:8080/v1",  # ← Agent Firewall
)
```

### AutoGen Example

```python
config_list = [{
    "model": "gpt-4o",
    "base_url": "http://localhost:8080/v1",  # ← Agent Firewall
    "api_key": os.environ["OPENAI_API_KEY"],
}]
```

## 📊 How It Compares

| Feature | Agent Firewall | Langfuse | Helicone | Guardrails AI | LangGraph |
|---------|:-:|:-:|:-:|:-:|:-:|
| **Cost monitoring** | ✅ | ✅ | ✅ | ❌ | ❌ |
| **Cost enforcement (kill)** | ✅ | ❌ | ❌ | ❌ | ❌ |
| **Loop detection** | ✅ | ❌ | ❌ | ❌ | Partial |
| **Circuit breaker** | ✅ | ❌ | ❌ | ❌ | ❌ |
| **Token velocity alerts** | ✅ | ❌ | ❌ | ❌ | ❌ |
| **Content safety** | ❌ | ❌ | ❌ | ✅ | ❌ |
| **Tracing/observability** | Basic | ✅ | ✅ | ❌ | ✅ |
| **Zero-SDK integration** | ✅ | ❌ | ✅ | ❌ | ❌ |
| **Self-hosted** | ✅ | ✅ | ❌ | ✅ | ✅ |
| **Open source** | ✅ | ✅ | ❌ | ✅ | ✅ |

**TL;DR**: Observability tools (Langfuse, Helicone) show you what happened. Content guardrails (Guardrails AI) filter what agents say. **Agent Firewall stops agents from going rogue.** They're complementary.

## 🗺️ Roadmap

- [x] Reverse proxy with policy engine
- [x] Budget guard (per-session cost limits)
- [x] Circuit breaker with automatic isolation
- [x] Token velocity anomaly detection
- [x] Prometheus metrics
- [x] Webhook alerts (Slack/Discord)
- [ ] Call graph visualization (DAG of agent interactions)
- [ ] Policy-as-code (YAML/OPA rule definitions)
- [ ] Redis-backed session store (multi-instance)
- [ ] Streaming support (SSE token counting)
- [ ] Response replay from checkpoint
- [ ] Dashboard UI
- [ ] Python SDK (thin middleware for deeper integration)
- [ ] Multi-tenant support (per-team budgets)

## 🤝 Contributing

PRs welcome. If you've been burned by runaway agents, you know why this exists.

```bash
# Dev setup
git clone https://github.com/agentfirewall/agent-firewall.git
cd agent-firewall
go run ./cmd/agent-firewall
```

## 📄 License

Apache 2.0 — see [LICENSE](LICENSE).

---

**If this solves a real problem for you, ⭐ star the repo** — it helps others find it.

Built by developers who got tired of waking up to surprise API bills.
