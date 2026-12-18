// Minimal JS: switch between formatted and text, copy, send the actions of the
// panel and listen to the stream of the server. The rules (marks, states,
// filters, secrets, what the panel is) are all in the server; here a change
// only makes the page read the regions it already has, and an action collects
// the fields of its panel (data-campo) and posts them as JSON. What an answer
// may say to the page is in aplicar: erros, saidas, campos and visivel.

// ---- the page of a failure talking to the server: tries again by itself ----
if (document.querySelector("[data-repetir]")) {
  setTimeout(() => location.reload(), 15000);
  window.addEventListener("online", () => location.reload());
}

// ---- formatted / text / copy (one delegated listener) ----
document.addEventListener("click", async (ev) => {
  const btn = ev.target.closest("button[data-acao]");
  if (!btn) return;
  const id = btn.dataset.msg;
  if (btn.dataset.acao === "alternar") {
    const fmt = document.getElementById("fmt-" + id);
    const cru = document.getElementById("cru-" + id);
    if (!fmt || !cru) return;
    const mostrarFormatado = fmt.hidden;
    fmt.hidden = !mostrarFormatado;
    cru.hidden = mostrarFormatado;
    btn.textContent = mostrarFormatado ? "Ver texto" : "Ver formatado";
    const faixa = document.getElementById("faixa-" + id); // só em mensagem marcada
    if (faixa) faixa.hidden = !mostrarFormatado;
  } else if (btn.dataset.acao === "copiar") {
    const src = document.getElementById("src-" + id);
    if (!src) return;
    try {
      await navigator.clipboard.writeText(src.value);
      const antes = btn.textContent;
      btn.textContent = "Copiado";
      setTimeout(() => { btn.textContent = antes; }, 1500);
    } catch (e) {
      btn.textContent = "Não foi possível copiar";
    }
  }
});

// ---- reading the page again ----
let velha = false; // something changed while the tab was hidden

// atualizar reads this same page again and swaps its regions: the filters
// and the list, the header of the thread, the badges; the messages that
// were not there are added at the end (the others keep their state). The
// regions that have a key (the panel, the form to continue) are swapped only
// when it changed (or forcar): what was typed in them stays.
async function atualizar(forcar = false) {
  velha = false;
  let doc;
  try {
    const r = await fetch(location.href, { credentials: "same-origin", headers: { Accept: "text/html" } });
    if (!r.ok) return;
    doc = new DOMParser().parseFromString(await r.text(), "text/html");
  } catch (e) {
    return;
  }
  for (const novo of doc.querySelectorAll("[data-regiao]")) {
    const atual = document.getElementById(novo.id);
    if (!atual) continue;
    if (novo.dataset.chave !== undefined && !forcar && atual.dataset.chave === novo.dataset.chave) continue;
    atual.replaceWith(novo);
  }
  const msgs = document.getElementById("mensagens");
  if (msgs) {
    for (const m of doc.querySelectorAll("#mensagens > .msg")) {
      if (!document.getElementById(m.id)) msgs.append(m);
    }
  }
}

// ---- the actions of the panel ----
function resultado(texto) {
  const el = document.getElementById("acao-resultado");
  if (!el) return;
  el.textContent = texto || "";
  el.hidden = !texto;
}

async function enviarJSON(url, corpo) {
  let r, dados = {};
  try {
    r = await fetch(url, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json", "X-Asterism": "1" },
      body: JSON.stringify(corpo),
    });
    dados = await r.json().catch(() => ({}));
  } catch (e) {
    return { ok: false, dados: { erro: "Sem resposta do servidor.", semResposta: true } };
  }
  return { ok: r.ok, dados };
}

// aplicar is what an answer of the server may say to the page, by name (the
// names are the ones of the attributes): "erros" is a sentence per field
// (data-erro; the ones not named are cleared, but only when comErros), "saidas"
// are texts (data-saida), "campos" are values (data-campo) and "visivel" says
// what shows (data-visivel).
function aplicar(dados, comErros) {
  if (comErros) {
    const erros = dados.erros || {};
    for (const el of document.querySelectorAll("[data-erro]")) {
      el.textContent = erros[el.dataset.erro] || "";
      el.hidden = !el.textContent;
    }
  }
  const saidas = dados.saidas || {};
  for (const el of document.querySelectorAll("[data-saida]")) {
    if (!(el.dataset.saida in saidas)) continue;
    el.textContent = saidas[el.dataset.saida];
    el.hidden = !el.textContent;
  }
  const campos = dados.campos || {};
  for (const el of document.querySelectorAll("[data-campo]")) {
    if (!(el.dataset.campo in campos)) continue;
    if (el.type === "checkbox") el.checked = !!campos[el.dataset.campo];
    else el.value = campos[el.dataset.campo];
  }
  const visivel = dados.visivel || {};
  for (const el of document.querySelectorAll("[data-visivel]")) {
    if (el.dataset.visivel in visivel) el.hidden = !visivel[el.dataset.visivel];
  }
}

// campos reads the fields of the panel: text, numbers (data-tipo="num") and checkboxes.
function campos(painel) {
  const corpo = {};
  if (!painel) return corpo;
  for (const el of painel.querySelectorAll("[data-campo]")) {
    corpo[el.dataset.campo] = el.type === "checkbox" ? el.checked : el.dataset.tipo === "num" ? Number(el.value) : el.value;
  }
  return corpo;
}

async function acao(btn, extra = {}) {
  const painel = btn.closest(".painel");
  const corpo = { ...campos(painel), ...extra };
  if (btn.dataset.corpo) Object.assign(corpo, JSON.parse(btn.dataset.corpo));
  const botoes = painel ? Array.from(painel.querySelectorAll("button")) : [btn];
  const antes = botoes.map((b) => b.disabled);
  botoes.forEach((b) => { b.disabled = true; });
  resultado(btn.dataset.ocupado || "");
  const { ok, dados } = await enviarJSON(btn.dataset.api, corpo);
  if (dados.confirmar && window.confirm(dados.texto || "")) {
    botoes.forEach((b, i) => { b.disabled = antes[i]; });
    return acao(btn, { ...extra, confirmar: true });
  }
  resultado(dados.erro || dados.aviso || "");
  aplicar(dados, true);
  if (painel && Array.isArray(dados.apagar)) { // the server says when a secret (the access key) goes out of the form
    for (const el of painel.querySelectorAll("[data-campo]")) {
      if (dados.apagar.includes(el.dataset.campo)) el.value = "";
    }
  }
  if (ok && /^[a-z0-9_]{1,80}$/.test(dados.thread || "")) { // a new request: open its thread
    location.assign("/t/" + dados.thread);
    return;
  }
  if (ok && /^\/[a-z0-9_\/]{0,90}$/.test(dados.ir || "")) { // the wizard and the gate of the name end on a page
    location.assign(dados.ir);
    return;
  }
  if (ok && painel && painel.isConnected) {
    for (const el of painel.querySelectorAll("[data-limpar]")) { // the text went out: the field is empty again
      el.value = "";
      if (el.matches("[data-segredos]")) escanear(el);
    }
  }
  if (painel && painel.isConnected) {
    botoes.forEach((b, i) => { b.disabled = antes[i]; });
    if (dados.mantido) for (const m of painel.querySelectorAll("[data-mantido]")) m.hidden = false;
    if (dados.achados) for (const a of painel.querySelectorAll("textarea[data-segredos]")) escanear(a); // the server found a secret the list did not show yet
    for (const p of dados.pareceres || []) {
      for (const el of painel.querySelectorAll(".parecer[data-parecer]")) {
        if (el.dataset.parecer !== p.codigo) continue;
        el.querySelector(".parecer-valor").textContent = p.parecer || "";
        el.querySelector(".parecer-porque").textContent = p.porque || "";
        el.hidden = false;
      }
    }
  }
  if (ok && !dados.pareceres) await atualizar();
  else if (dados.mudou) await atualizar(true); // the request changed: a new panel, unchecked
}

document.addEventListener("click", (ev) => {
  const ir = ev.target.closest("button[data-ir]"); // a step of the wizard (the server checks it at the end)
  if (ir) {
    for (const el of document.querySelectorAll('[data-visivel^="passo-"]')) el.hidden = el.dataset.visivel !== ir.dataset.ir;
    return;
  }
  const btn = ev.target.closest("button[data-api]");
  if (btn && !btn.disabled) {
    if (btn.dataset.confirmar && !window.confirm(btn.dataset.confirmar)) return;
    acao(btn);
    return;
  }
  const trocar = ev.target.closest("button[data-trocar]");
  if (trocar && !trocar.disabled) {
    const area = trocar.closest("[data-lista-segredos]").previousElementSibling; // the field of this list
    if (area && area.matches("textarea[data-segredos]")) escanear(area, Number(trocar.dataset.trocar));
  }
});

// A field of the profile that changes what the commands are (the preset, the
// argv, the model): the server answers what that does, and writes nothing.
async function conferir(el) {
  const { ok, dados } = await enviarJSON(el.dataset.conferir, { ...campos(el.closest(".painel")), origem: el.dataset.campo });
  if (ok) aplicar(dados, false);
}

document.addEventListener("input", (ev) => {
  const t = ev.target;
  if (!t.dataset || !t.dataset.conferir) return;
  clearTimeout(t._conferir);
  t._conferir = setTimeout(() => conferir(t), 200);
});

// "Ciente" enables the accept button.
document.addEventListener("change", (ev) => {
  const el = ev.target;
  if (!el.dataset || !el.dataset.libera) return;
  const painel = el.closest(".painel");
  const alvo = painel && painel.querySelector('[data-botao="' + el.dataset.libera + '"]');
  if (alvo) alvo.disabled = !el.checked;
});

// The possible secrets of an edited text are looked up by the server; the page
// lists them (the text is never echoed, only its ends), swaps one for [REDACTED]
// when asked, and holds the send button while one is left.
async function escanear(area, trocar) {
  const corpo = { texto: area.value };
  if (trocar !== undefined) corpo.trocar = trocar;
  const { ok, dados } = await enviarJSON("/api/segredos", corpo);
  if (!ok) return;
  if (typeof dados.texto === "string") area.value = dados.texto;
  const painel = area.closest(".painel");
  const lista = area.nextElementSibling; // the list of this field comes right after it
  if (!lista || !lista.matches("[data-lista-segredos]")) return;
  lista.replaceChildren();
  (dados.achados || []).forEach((a, i) => {
    const li = document.createElement("li");
    const code = document.createElement("code");
    code.textContent = a.rotulo;
    const b = document.createElement("button");
    b.type = "button";
    b.dataset.trocar = String(i);
    b.textContent = lista.dataset.substituir || "";
    li.append(code, " ", b);
    lista.append(li);
  });
  lista.hidden = !(dados.achados || []).length;
  // Only the text that is reviewed holds its button; one the person writes is
  // confirmed by the server at the send.
  const trava = area.dataset.trava && painel.querySelector('[data-botao="' + area.dataset.trava + '"]');
  if (trava) trava.disabled = (dados.achados || []).length > 0;
}

document.addEventListener("input", (ev) => {
  const t = ev.target;
  if (!t.matches || !t.matches("textarea[data-segredos]")) return;
  clearTimeout(t._espera);
  t._espera = setTimeout(() => escanear(t), 300);
});

// ---- the stream ----
const pagina = document.body.dataset.pagina; // only pages of a signed-in person have it
if (pagina) iniciar();

function iniciar() {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  const aba = Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
  const visivel = () => document.visibilityState === "visible";
  let timer = 0;

  const origem = new EventSource("/api/stream?aba=" + aba + "&visivel=" + (visivel() ? "1" : "0"));
  const json = (ev) => { try { return JSON.parse(ev.data); } catch (e) { return {}; } };

  // The server must know whether this tab is on screen (the system
  // notification only goes when none is). Also on reconnect.
  const dizerVisibilidade = () => fetch("/api/aba", {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-Asterism": "1" },
    body: JSON.stringify({ aba, visivel: visivel() }),
  }).catch(() => {});
  origem.addEventListener("open", dizerVisibilidade);
  document.addEventListener("visibilitychange", () => {
    dizerVisibilidade();
    if (visivel() && velha) atualizar();
  });

  origem.addEventListener("conn", (ev) => {
    const c = json(ev);
    const el = document.getElementById("conn");
    if (el) {
      el.textContent = c.texto || "";
      el.className = "pilula tom-" + (c.tom || "neutro");
    }
    const erro = document.getElementById("conn-erro");
    if (erro) {
      erro.textContent = c.erro || "";
      erro.hidden = !c.erro;
    }
  });

  origem.addEventListener("versao", (ev) => {
    const el = document.getElementById("versao");
    if (!el) return;
    el.textContent = json(ev).texto || "";
    el.hidden = !el.textContent;
  });

  origem.addEventListener("mudou", () => {
    if (!visivel()) { velha = true; return; } // reading the page marks the thread as read
    clearTimeout(timer);
    timer = setTimeout(atualizar, 300);
  });

  origem.addEventListener("aviso", (ev) => cartao(json(ev)));

  function cartao(a) {
    const area = document.getElementById("avisos");
    if (!area) return;
    const card = document.createElement("div");
    card.className = "card tom-" + (a.tom || "azul");
    const caixa = /^[a-z0-9_]{1,80}$/.test(a.thread || "") ? document.createElement("a") : document.createElement("div");
    if (caixa.tagName === "A") caixa.href = "/t/" + a.thread;
    const t = document.createElement("div");
    t.className = "card-titulo";
    t.textContent = a.titulo || "";
    caixa.append(t);
    for (const txt of [a.corpo, a.de]) {
      if (!txt) continue;
      const p = document.createElement("div");
      p.className = "meta";
      p.textContent = txt;
      caixa.append(p);
    }
    card.append(caixa);
    area.append(card);
    setTimeout(() => card.remove(), 8000);
  }
}
