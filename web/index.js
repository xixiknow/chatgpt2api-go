import Alpine from "alpinejs";
import dayjs from "dayjs";
import { EventSourceParserStream } from "eventsource-parser/stream";

/* ---------- 请求与登录态 ---------- */
const SESSION_KEY = "chatgpt2api_session";

const session = {
  get: () => JSON.parse(localStorage.getItem(SESSION_KEY)),
  set: (value) => localStorage.setItem(SESSION_KEY, JSON.stringify(value)),
  clear: () => localStorage.removeItem(SESSION_KEY),
};

function errorText(value) {
  if (typeof value === "string") return value;
  if (!value || typeof value !== "object") return "";
  return typeof value.message === "string" ? value.message : errorText(value.error);
}

async function send(path, { method = "GET", body, headers = {}, key = session.get()?.key, signal } = {}) {
  const json = body !== undefined && !(body instanceof FormData);
  const response = await fetch(path, {
    method,
    signal,
    headers: { ...(key ? { Authorization: `Bearer ${key}` } : {}), ...(json ? { "Content-Type": "application/json" } : {}), ...headers },
    body: json ? JSON.stringify(body) : body,
  });
  if (response.status === 401 && path !== "/auth/login") {
    session.clear();
    location.replace("/login");
    return new Promise(() => {});
  }
  if (!response.ok) {
    const payload = await response.json().catch(() => ({}));
    throw new Error(errorText(payload.detail) || errorText(payload.error) || payload.message || `请求失败（${response.status}）`);
  }
  return response;
}

/** 发送请求并解析 JSON 响应；options 支持 method / body / headers / key / signal。 */
async function api(path, options) {
  return (await send(path, options)).json();
}

/** 获取二进制响应，用于音频与压缩包下载。 */
api.blob = async (path, options) => (await send(path, options)).blob();

/** 以 SSE 方式读取流式响应，逐条回调解析后的事件；支持 AbortSignal 停止生成。 */
api.stream = async (path, body, onEvent, signal) => {
  const response = await send(path, { method: "POST", body, signal });
  const reader = response.body.pipeThrough(new TextDecoderStream()).pipeThrough(new EventSourceParserStream()).getReader();
  while (true) {
    const { done, value } = await reader.read();
    if (done || value.data === "[DONE]") return;
    const event = JSON.parse(value.data);
    if (event.error) throw new Error(errorText(event.error));
    onEvent(event);
  }
};

/* ---------- 通用函数与组件 ---------- */
/* ---------- 格式化 ---------- */
const fmtTime = (value) => value ? dayjs(value).format("YYYY-MM-DD HH:mm:ss") : "—";
const fmtShort = (value) => value ? dayjs(value).format("MM-DD HH:mm") : "—";
const fmtNumber = (value) => new Intl.NumberFormat("zh-CN").format(value);

function fmtBytes(bytes) {
  const index = bytes === 0 ? 0 : Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), 4);
  return `${new Intl.NumberFormat("zh-CN", { maximumFractionDigits: 1 }).format(bytes / 1024 ** index)} ${["B", "KB", "MB", "GB", "TB"][index]}`;
}

function fmtDuration(ms) {
  if (typeof ms !== "number") return "—";
  if (ms < 1000) return `${ms} ms`;
  if (ms < 60000) return `${(ms / 1000).toFixed(1)} s`;
  return `${Math.floor(ms / 60000)}m ${Math.floor(ms % 60000 / 1000)}s`;
}

/* ---------- 文件与下载 ---------- */
const readDataUrl = (file) => new Promise((resolve, reject) => {
  const reader = new FileReader();
  reader.onload = () => resolve(reader.result);
  reader.onerror = () => reject(reader.error);
  reader.readAsDataURL(file);
});

async function urlToFile(url, name) {
  const blob = await (await fetch(url)).blob();
  return new File([blob], name, { type: blob.type });
}

function saveBlob(blob, name) {
  const url = URL.createObjectURL(blob);
  const link = Object.assign(document.createElement("a"), { href: url, download: name });
  document.body.append(link);
  link.click();
  link.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10000);
}

/** 生成唯一 ID。crypto.randomUUID 只在安全上下文（HTTPS、localhost）可用，HTTP 访问时降级。 */
function uid() {
  if (globalThis.crypto?.randomUUID) return crypto.randomUUID();
  const bytes = new Uint8Array(16);
  if (globalThis.crypto?.getRandomValues) crypto.getRandomValues(bytes);
  else for (let index = 0; index < bytes.length; index++) bytes[index] = Math.floor(Math.random() * 256);
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  const hex = Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

/** 复制文本。navigator.clipboard 同样只在安全上下文可用，HTTP 访问时退回 execCommand。 */
async function writeClipboard(text) {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return;
    } catch {
      // 权限被拒或页面不是安全上下文时退回下面的兜底方案
    }
  }
  const area = Object.assign(document.createElement("textarea"), { value: text });
  area.setAttribute("readonly", "");
  area.style.position = "fixed";
  area.style.opacity = "0";
  document.body.append(area);
  area.select();
  const copied = document.execCommand("copy");
  area.remove();
  if (!copied) throw new Error("当前浏览器不支持复制，请手动选择文本复制");
}

/* ---------- 反馈 ---------- */
/** 只在失败、需要等待或需要用户处理时调用，成功状态由界面变化体现。 */
function toast(text, type = "error", icon = "") {
  const store = Alpine.store("toast");
  const item = { id: uid(), text, type, icon };
  store.items.push(item);
  setTimeout(() => store.items.splice(store.items.indexOf(item), 1), type === "error" ? 6000 : 4000);
}

/** 确认弹窗，返回用户是否确认。 */
function confirmDialog({ title, text = "", ok = "确认", danger = true }) {
  return new Promise((resolve) => Object.assign(Alpine.store("confirm"), { open: true, title, text, ok, danger, resolve }));
}

/** 打开全屏图片查看器，images 为 { src, thumb, meta } 数组。 */
function lightbox(images, index = 0) {
  Object.assign(Alpine.store("lightbox"), { images, index, scale: 1, x: 0, y: 0, dragging: false, open: true });
}

/** 最短列瀑布流分桶：按高宽比累加分配，避免 CSS columns 顺序错乱。 */
function distributeMasonry(items, colCount = 4) {
  const cols = Array.from({ length: Math.max(1, colCount) }, () => []);
  const heights = Array(cols.length).fill(0);
  for (const item of items) {
    let minIdx = 0;
    for (let i = 1; i < heights.length; i++) if (heights[i] < heights[minIdx]) minIdx = i;
    cols[minIdx].push(item);
    const ratio = item.width && item.height ? item.height / item.width : 1;
    heights[minIdx] += Math.min(2.5, Math.max(0.4, ratio));
  }
  return cols;
}

const masonryColCount = () => innerWidth >= 1400 ? 5 : innerWidth >= 1100 ? 4 : innerWidth >= 760 ? 3 : 2;

const REDRAW_KEY = "chatgpt2api:redraw_handoff";
function handoffRedraw(item) {
  const rel = item.image_rel || item.rel || "";
  sessionStorage.setItem(REDRAW_KEY, JSON.stringify({ rel, url: rel ? `/images/${rel}` : item.url, prompt: item.is_edit ? "" : (item.prompt || ""), name: item.name || "reference.png" }));
  navigate("/chat");
}

const QUOTA_FIELDS = [
  { key: "image_daily", label: "画图 · 日额度" },
  { key: "image_monthly", label: "画图 · 月额度" },
  { key: "image_total", label: "画图 · 总额度" },
  { key: "chat_daily", label: "对话 · 日额度" },
  { key: "chat_monthly", label: "对话 · 月额度" },
  { key: "chat_total", label: "对话 · 总额度" },
];

/** 复制文本，并让触发元素短暂高亮作为反馈。 */
async function copyText(text, el) {
  await writeClipboard(text);
  el.animate([{ background: "var(--color-success-soft)" }, { background: "transparent" }], { duration: 800 });
}

let markdownLib;
/** Markdown 渲染：按需加载 marked 与 DOMPurify，并为代码块附加一键复制按钮。 */
async function markdown(text) {
  markdownLib ??= Promise.all([import("marked"), import("dompurify")]);
  const [{ marked }, { default: purify }] = await markdownLib;
  const html = purify.sanitize(marked.parse(text || "", { breaks: true }));
  return html.replace(/<pre><code/g, `<div class="code-block"><button type="button" class="code-copy" data-copy-code>复制</button><pre><code`).replace(/<\/code><\/pre>/g, `</code></pre></div>`);
}

document.addEventListener("click", (event) => {
  const btn = event.target.closest("[data-copy-code]");
  if (!btn) return;
  const code = btn.parentElement?.querySelector("code")?.textContent || "";
  writeClipboard(code).then(() => {
    const old = btn.textContent;
    btn.textContent = "已复制";
    setTimeout(() => btn.textContent = old, 1200);
  }).catch(() => {});
});

/* ---------- Web Components ---------- */
customElements.define("ui-icon", class extends HTMLElement {
  static observedAttributes = ["name"];
  attributeChangedCallback() {
    this.innerHTML = `<svg aria-hidden="true"><use href="#${this.getAttribute("name")}"></use></svg>`;
  }
});

/** 把浮层定位到触发按钮下方，空间不足时改为上方。 */
function anchor(button, panel, height) {
  const rect = button.getBoundingClientRect();
  const above = rect.bottom + height > innerHeight && rect.top > height;
  Object.assign(panel.style, { minWidth: `${rect.width}px`, left: `${Math.min(rect.left, innerWidth - panel.offsetWidth - 8)}px`, top: above ? "auto" : `${rect.bottom + 4}px`, bottom: above ? `${innerHeight - rect.top + 4}px` : "auto" });
}

/** 模型标签：显示 GPT 图标与模型名称，点击复制。 */
customElements.define("ui-model", class extends HTMLElement {
  static observedAttributes = ["name"];
  attributeChangedCallback() {
    const name = this.getAttribute("name");
    this.innerHTML = `<button type="button" class="model-chip" title="点击复制"><ui-icon name="openai" class="icon-sm"></ui-icon><span class="truncate"></span></button>`;
    this.querySelector("span").textContent = name;
    this.firstChild.onclick = () => writeClipboard(name).then(() => toast(`已复制 ${name}`, "success", "openai"), (error) => toast(error.message));
  }
});

/**
 * 下拉选择：替代浏览器原生选择面板。用法 <ui-select x-model="value"><option value="a">A</option></ui-select>，
 * 选项可由 x-for 生成；支持 placeholder、disabled、variant="ghost"、block 类，以及 multiple（值为数组，可多选）。
 */
customElements.define("ui-select", class extends HTMLElement {
  static observedAttributes = ["disabled", "placeholder"];
  #value = "";

  connectedCallback() {
    if (this.button) return;
    this.button = Object.assign(document.createElement("button"), { type: "button" });
    this.label = document.createElement("span");
    this.label.className = "truncate";
    this.button.append(this.label, Object.assign(document.createElement("ui-icon"), { className: "icon-sm text-subtle" }));
    this.button.lastChild.setAttribute("name", "chevron-down");
    this.panel = Object.assign(document.createElement("div"), { className: "dropdown-popover", popover: "auto" });
    this.append(this.button, this.panel);
    this.button.addEventListener("click", () => this.panel.togglePopover() && anchor(this.button, this.panel, 320));
    new MutationObserver((records) => records.some((record) => !this.button.contains(record.target) && !this.panel.contains(record.target)) && this.render()).observe(this, { childList: true, subtree: true, characterData: true, attributeFilter: ["value"] });
    this.render();
  }

  attributeChangedCallback() {
    if (this.button) this.render();
  }

  get value() {
    return this.#value;
  }

  set value(value) {
    this.#value = value;
    if (this.button) this.render();
  }

  get options() {
    return [...this.querySelectorAll(":scope > option")];
  }

  icon() {
    const icon = Object.assign(document.createElement("ui-icon"), { className: "icon-sm" });
    icon.setAttribute("name", this.getAttribute("icon"));
    return icon;
  }

  render() {
    const multiple = this.hasAttribute("multiple");
    const values = Array.isArray(this.#value) ? this.#value : [];
    const selected = (option) => multiple ? values.includes(option.value) : option.value === String(this.#value);
    const current = this.options.find(selected);
    this.label.textContent = multiple ? this.options.filter(selected).map((option) => option.textContent).join(" · ") || this.getAttribute("placeholder") : current ? current.textContent : this.getAttribute("placeholder");
    if (current && this.hasAttribute("icon")) this.label.prepend(this.icon());
    this.label.classList.toggle("text-subtle", !current);
    this.button.disabled = this.hasAttribute("disabled");
    this.panel.replaceChildren(...this.options.map((option) => {
      const item = Object.assign(document.createElement("button"), { type: "button", className: "dropdown-option", textContent: option.textContent });
      if (this.hasAttribute("icon")) item.prepend(this.icon());
      if (multiple) {
        const check = Object.assign(document.createElement("ui-icon"), { className: "icon-sm dropdown-check" });
        check.setAttribute("name", "check");
        item.prepend(check);
      }
      item.setAttribute("aria-selected", selected(option));
      item.addEventListener("click", () => {
        if (multiple) {
          const next = values.includes(option.value) ? values.filter((value) => value !== option.value) : this.options.map((item) => item.value).filter((value) => value === option.value || values.includes(value));
          if (!next.length) return;
          this.#value = next;
        } else {
          this.#value = option.value;
          this.panel.hidePopover();
        }
        this.render();
        const detail = this.#value;
        this.dispatchEvent(new CustomEvent("input", { detail, bubbles: true }));
        this.dispatchEvent(new CustomEvent("change", { detail, bubbles: true }));
      });
      return item;
    }));
  }
});

/**
 * 分页：<ui-pager :page="page" :size="size" :total="total" @change="...">，
 * 居中显示总条数、当前页 / 总页数与每页数量，change 事件 detail 为 { page, size }。
 */
customElements.define("ui-pager", class extends HTMLElement {
  static observedAttributes = ["page", "size", "total", "sizes"];

  attributeChangedCallback() {
    const page = Number(this.getAttribute("page"));
    const size = Number(this.getAttribute("size"));
    const total = Number(this.getAttribute("total"));
    const pages = Math.max(1, Math.ceil(total / size));
    const sizes = (this.getAttribute("sizes") || "10,20,50,100").split(",");
    this.innerHTML = `
      <span>共 ${fmtNumber(total)} 条</span>
      <button type="button" class="btn btn-ghost btn-xs btn-square" data-page="${page - 1}" ${page <= 1 ? "disabled" : ""} aria-label="上一页"><ui-icon name="chevron-left" class="icon-sm"></ui-icon></button>
      <span class="num">${page} / ${pages}</span>
      <button type="button" class="btn btn-ghost btn-xs btn-square" data-page="${page + 1}" ${page >= pages ? "disabled" : ""} aria-label="下一页"><ui-icon name="chevron-right" class="icon-sm"></ui-icon></button>
      <ui-select variant="ghost">${sizes.map((item) => `<option value="${item}">${item} 条/页</option>`).join("")}</ui-select>`;
    const select = this.querySelector("ui-select");
    select.value = String(size);
    select.addEventListener("change", (event) => {
      event.stopPropagation();
      this.emit(1, Number(event.detail));
    });
    this.querySelectorAll("[data-page]").forEach((button) => button.addEventListener("click", () => this.emit(Number(button.dataset.page), size)));
  }

  emit(page, size) {
    this.dispatchEvent(new CustomEvent("change", { detail: { page, size } }));
  }
});

/**
 * 日期选择：原生实现的日历浮层，周一开始。mode="range" 时 x-model 值为 [开始, 结束]，否则为单个日期（YYYY-MM-DD）；未选择时为空。
 */
customElements.define("ui-date", class extends HTMLElement {
  #value = "";

  connectedCallback() {
    if (this.button) return;
    this.range = this.getAttribute("mode") === "range";
    this.button = Object.assign(document.createElement("button"), { type: "button" });
    this.panel = Object.assign(document.createElement("div"), { className: "dropdown-popover date-panel", popover: "auto" });
    this.append(this.button, this.panel);
    this.button.addEventListener("click", (event) => event.target.closest("[data-clear]") ? this.pick(this.range ? [] : "") : this.panel.togglePopover() && anchor(this.button, this.panel, 320));
    this.panel.addEventListener("beforetoggle", (event) => {
      if (event.newState !== "open") return;
      const first = [this.#value].flat()[0];
      this.month = (first ? dayjs(first) : dayjs()).startOf("month");
      this.start = "";
      this.renderPanel();
    });
    this.panel.addEventListener("click", (event) => {
      const step = event.target.closest("[data-step]");
      const day = event.target.closest("[data-day]")?.dataset.day;
      if (step) {
        this.month = this.month.add(Number(step.dataset.step), "month");
        this.renderPanel();
      } else if (day && this.range && !this.start) {
        this.start = this.hover = day;
        this.renderPanel();
      } else if (day) {
        this.pick(this.range ? [this.start, day].sort() : day);
      }
    });
    this.panel.addEventListener("mouseover", (event) => {
      const day = event.target.closest("[data-day]")?.dataset.day;
      if (!this.start || !day || day === this.hover) return;
      this.hover = day;
      this.renderPanel();
    });
    this.render();
  }

  get value() {
    return this.#value;
  }

  set value(value) {
    this.#value = value;
    if (this.button) this.render();
  }

  pick(value) {
    this.#value = value;
    this.render();
    this.panel.hidePopover();
    this.dispatchEvent(new CustomEvent("input", { detail: value, bubbles: true }));
  }

  render() {
    const text = [this.#value].flat().join(" 至 ");
    this.button.innerHTML = `<ui-icon name="calendar-days" class="icon-sm text-subtle"></ui-icon><span class="grow truncate${text ? "" : " text-subtle"}">${text || this.getAttribute("placeholder")}</span>${text ? `<span class="date-clear" data-clear role="button" aria-label="清除日期"><ui-icon name="x" class="icon-sm"></ui-icon></span>` : ""}`;
  }

  renderPanel() {
    const picked = [this.#value].flat();
    const [from, to] = this.start ? [this.start, this.hover].sort() : [picked[0], picked.at(-1)];
    const today = dayjs().format("YYYY-MM-DD");
    const begin = this.month.subtract((this.month.day() + 6) % 7, "day");
    const days = Array.from({ length: 42 }, (_, index) => begin.add(index, "day")).map((day) => {
      const key = day.format("YYYY-MM-DD");
      const classes = [day.month() !== this.month.month() && "outside", key === today && "today", from && key >= from && key <= to && "in-range", (key === from || key === to) && "edge"].filter(Boolean).join(" ");
      return `<button type="button" class="date-day ${classes}" data-day="${key}">${day.date()}</button>`;
    });
    this.panel.innerHTML = `
      <div class="date-head">
        <button type="button" class="btn btn-ghost btn-xs btn-square" data-step="-1" aria-label="上个月"><ui-icon name="chevron-left" class="icon-sm"></ui-icon></button>
        <span class="num">${this.month.format("YYYY 年 M 月")}</span>
        <button type="button" class="btn btn-ghost btn-xs btn-square" data-step="1" aria-label="下个月"><ui-icon name="chevron-right" class="icon-sm"></ui-icon></button>
      </div>
      <div class="date-grid">${["一", "二", "三", "四", "五", "六", "日"].map((name) => `<span class="date-week">${name}</span>`).join("")}${days.join("")}</div>`;
  }
});

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

/* ---------- 页面：login ---------- */
Alpine.data("login", () => ({
  mode: "login",
  key: "",
  visible: false,
  cdkCode: "",
  cdkUser: "",
  redeemed: null,
  loading: false,
  error: "",

  async submit() {
    this.loading = true;
    try {
      const data = await api("/auth/login", { method: "POST", body: {}, key: this.key });
      session.set({ key: this.key, role: data.role, name: data.name, tier: data.account_tier || "free" });
      this.$go("/");
    } catch (error) {
      this.error = error.message;
    } finally {
      this.loading = false;
    }
  },

  async redeem() {
    this.loading = true;
    this.error = "";
    try {
      this.redeemed = await api("/api/cdk/redeem", { method: "POST", body: { code: this.cdkCode.trim(), user_name: this.cdkUser.trim() }, key: "" });
    } catch (error) {
      this.error = error.message;
    } finally {
      this.loading = false;
    }
  },

  async loginWithRedeemed() {
    if (!this.redeemed?.key) return;
    this.key = this.redeemed.key;
    await this.submit();
  },
}));

/* ---------- 页面：overview ---------- */
Alpine.data("overview", () => {
  let chart;
  const timers = {};

  return {
    period: "24h",
    calls: null,
    system: null,
    callsError: "",
    systemError: "",
    loading: false,
    modelPage: 1,
    modelSize: 8,

    init() {
      this.poll("calls", 30000);
      this.poll("system", 5000);
      this.$watch("period", () => {
        chart?.destroy();
        chart = undefined;
        this.calls = null;
        this.modelPage = 1;
        this.load("calls");
      });
    },

    destroy() {
      Object.values(timers).forEach(clearTimeout);
      chart?.destroy();
    },

    poll(kind, interval) {
      const tick = async () => {
        if (!document.hidden) await this.load(kind);
        timers[kind] = setTimeout(tick, interval);
      };
      tick();
    },

    async load(kind) {
      try {
        this[kind] = await api(kind === "calls" ? `/api/overview/calls?period=${this.period}` : "/api/overview/system");
        this[`${kind}Error`] = "";
        if (kind === "calls") this.drawChart();
      } catch (error) {
        this[`${kind}Error`] = error.message;
      }
    },

    async refresh() {
      this.loading = true;
      await Promise.all([this.load("calls"), this.load("system")]);
      this.loading = false;
    },

    rate: (value) => value === null ? "—" : `${value.toFixed(1)}%`,

    get metrics() {
      const { summary } = this.calls;
      return [
        { label: "调用量", icon: "activity", value: fmtNumber(summary.total), meta: `成功 ${fmtNumber(summary.success)} · 失败 ${fmtNumber(summary.failed)}` },
        { label: "成功率", icon: "circle-check", value: this.rate(summary.success_rate), meta: `已完成 ${fmtNumber(summary.success + summary.failed)}` },
        { label: "进行中", icon: "loader-circle", value: fmtNumber(summary.running), meta: "尚未完成的调用" },
        { label: "平均耗时", icon: "clock-3", value: summary.average_duration_ms === null ? "—" : `${(summary.average_duration_ms / 1000).toFixed(1)} s`, meta: "已完成调用" },
      ];
    },

    get pagedModels() {
      return this.calls.models.slice((this.modelPage - 1) * this.modelSize, this.modelPage * this.modelSize);
    },

    get resources() {
      const { memory, disk } = this.system ?? {};
      return [
        { label: "本进程内存", icon: "memory-stick", tip: memory ? `本服务进程占用内存占系统总内存的比例；系统可用 ${fmtBytes(memory.available)}` : "本服务进程占用内存占系统总内存的比例", percent: memory?.process_percent, meta: memory ? `${fmtBytes(memory.process)} · 系统整体 ${memory.percent.toFixed(1)}%（${fmtBytes(memory.used)} / ${fmtBytes(memory.total)}）` : "—" },
        { label: "磁盘", icon: "hard-drive", tip: disk ? `运行目录所在磁盘：${disk.path}` : "运行目录所在磁盘", percent: disk?.percent, meta: disk ? `${fmtBytes(disk.used)} / ${fmtBytes(disk.total)} · 剩余 ${fmtBytes(disk.free)}` : "—" },
      ];
    },

    async drawChart() {
      const { default: Chart } = await import("chart.js/auto");
      await this.$nextTick();
      const style = getComputedStyle(document.documentElement);
      const token = (name) => style.getPropertyValue(name).trim();
      const labels = this.calls.trend.map((item) => dayjs(item.time).format(this.period === "24h" ? "HH:mm" : "MM-DD HH:mm"));
      const datasets = [["success", "成功", "--chart-1"], ["failed", "失败", "--chart-2"], ["running", "进行中", "--chart-3"]].map(([key, label, color]) => ({
        label,
        data: this.calls.trend.map((item) => item[key]),
        backgroundColor: token(color),
        borderRadius: 4,
        maxBarThickness: 20,
        stack: "calls",
      }));
      if (chart) {
        Object.assign(chart.data, { labels, datasets });
        chart.update("none");
        return;
      }
      Chart.defaults.font.family = token("--font-sans");
      Chart.defaults.font.size = 12;
      Chart.defaults.color = token("--color-text-muted");
      chart = new Chart(this.$refs.trend, {
        type: "bar",
        data: { labels, datasets },
        options: {
          maintainAspectRatio: false,
          animation: false,
          interaction: { mode: "index", intersect: false },
          plugins: { legend: { position: "bottom", labels: { boxWidth: 8, boxHeight: 8, usePointStyle: true, pointStyle: "rectRounded" } } },
          scales: {
            x: { stacked: true, grid: { display: false }, border: { display: false }, ticks: { maxTicksLimit: 8, maxRotation: 0 } },
            y: { stacked: true, beginAtZero: true, border: { display: false }, grid: { color: token("--chart-grid") }, ticks: { precision: 0 } },
          },
        },
      });
    },
  };
});

/* ---------- 页面：chat ---------- */
const progressLabels = {
  queued: "排队中",
  selecting_account: "选择上游账号",
  getting_account: "确认可用账号",
  uploading: "上传图片",
  bootstrapping: "预热首页",
  getting_token: "获取凭证",
  preparing_conversation: "准备会话",
  starting_generation: "启动生成",
  generating: "正在创建图片",
  polling: "等待上游出图",
  downloading: "下载上游原图",
  upscaling: "正在超分放大",
  saving: "保存图片",
  receiving_image: "接收图片",
};
const ratios = [["1:1", 1024, 1024, "square"], ["2:3", 1024, 1536, "rectangle-vertical"], ["3:2", 1536, 1024, "rectangle-horizontal"], ["3:4", 1024, 1365, "rectangle-vertical"], ["4:3", 1365, 1024, "rectangle-horizontal"], ["9:16", 1088, 1920, "rectangle-vertical"], ["16:9", 1920, 1088, "rectangle-horizontal"], ["auto", 1024, 1024, "image"]];
const running = (part) => part.status === "queued" || part.status === "running";
const imagePart = (task, index, total, ratio) => ({ type: "image_task", task_id: String(task.id), index, total, ratio, status: task.status, progress: task.progress, elapsed_seconds: task.elapsed_seconds, duration_ms: task.duration_ms, url: task.results[0]?.url, error: task.error });
const userContent = (text, images) => images.length ? [...(text ? [{ type: "text", text }] : []), ...images.map((image) => ({ type: "image_url", image_url: { url: image.url } }))] : text;
const sizeOf = (settings) => settings.ratio === "auto" ? "auto" : ratios.find(([value]) => value === settings.ratio).slice(1, 3).join("x");
const fromUrl = async (url, name) => ({ id: uid(), name, url, file: await urlToFile(url, name) });
const relFromUrl = (url) => {
  const idx = (url || "").indexOf("/images/");
  return idx >= 0 ? url.slice(idx + "/images/".length).split("?")[0] : "";
};

const VIDEO_LINK_RE = /https?:\/\/(?:www\.)?(?:youtube\.com\/watch\?[^\s)]+|youtu\.be\/[A-Za-z0-9_-]+|bilibili\.com\/video\/(?:BV[0-9A-Za-z]{10}|av\d+)|b23\.tv\/[A-Za-z0-9]+)/gi;

function parseVideoLinks(text) {
  if (!text) return [];
  const matches = [...new Set(text.match(VIDEO_LINK_RE) || [])];
  return matches.map((raw) => {
    const yt = raw.match(/(?:youtube\.com\/watch\?.*?v=|youtu\.be\/)([A-Za-z0-9_-]{11})/i);
    if (yt) return { provider: "youtube", id: yt[1], url: raw, title: "YouTube 视频", thumb: `https://i.ytimg.com/vi/${yt[1]}/hqdefault.jpg`, embed: `https://www.youtube.com/embed/${yt[1]}?autoplay=1` };
    return { provider: "bilibili", url: raw, title: "Bilibili 视频", thumb: "", embed: "" };
  });
}

/** 创作模式：每个模式对应的记录类型，第一个为默认类型。 */
const creationModes = [
  { value: "chat", label: "聊天", icon: "message-circle", types: ["chat"] },
  { value: "image", label: "生图", icon: "image", types: ["image"] },
  { value: "voice", label: "语音", icon: "audio-lines", types: ["speech", "transcription"] },
];
const recordIcons = { chat: "message-circle", image: "image", speech: "audio-lines", transcription: "mic" };

Alpine.data("chat", () => {
  const retrying = new Set();
  let followed, recorder, streamAbort, dragDepth = 0;

  return {
    modes: creationModes,
    recordIcons,
    chatSuggestions: ["帮我润色一段产品发布文案", "对比 Go 和 Rust 在高并发服务中的取舍", "写一个带限流和重试的 HTTP 客户端"],
    imageSuggestions: ["雨夜赛博朋克霓虹街景，电影光影，超高清细节", "极简苹果风无线耳机产品海报，柔和棚拍光", "水彩手绘风格的京都春日樱花小巷"],
    efforts: [["", "默认思考"], ["low", "低思考"], ["medium", "中思考"], ["high", "高思考"], ["xhigh", "超高思考"]],
    voices: [
      ["juniper", "Juniper · 开朗轻快"],
      ["maple", "Maple · 欢快直率"],
      ["cove", "Cove · 沉稳直接"],
      ["breeze", "Breeze · 生动真诚"],
      ["orbit", "Spruce · 平静笃定"],
      ["glimmer", "Sol · 机敏松弛"],
      ["ember", "Ember · 自信乐观"],
      ["fathom", "Arbor · 随和百搭"],
      ["vale", "Vale · 明亮好奇"],
    ],
    formats: [["mp3", "MP3"], ["opus", "Opus"], ["aac", "AAC"], ["flac", "FLAC"], ["wav", "WAV"]],
    ratios,
    progressLabels,
    mode: "chat",
    type: "chat",
    list: [],
    loaded: {},
    activeId: null,
    renamingId: null,
    renameTitle: "",
    models: ["auto"],
    model: "auto",
    imageModels: [],
    effort: "",
    accountType: "auto",
    forceSwitch: false,
    webSearch: false,
    voice: "cove",
    format: "mp3",
    audio: null,
    recording: false,
    quota: null,
    settings: { ratio: "1:1", count: 1 },
    input: "",
    images: [],
    dragOver: false,
    replyContext: null,
    upscalingId: "",
    loading: false,
    streaming: false,
    error: "",
    sideOpen: false,
    gone: false,
    polling: new Set(),

    async init() {
      api("/v1/models").then((result) => {
        this.models = [...new Set(["auto", ...result.data.filter((item) => item.type !== "image").map((item) => item.id)])];
        this.imageModels = result.data.filter((item) => item.type === "image");
        if (this.mode === "image" && this.imageModels.length && !this.imageModels.some((m) => m.id === this.model)) {
          this.model = this.imageModels[0].id;
        }
      }).catch((error) => this.error = error.message);
      api("/api/conversations").then((result) => this.list = result).catch((error) => this.error = error.message);
      this.loadQuota();
      this.consumeRedrawHandoff();
    },

    destroy() {
      this.gone = true;
      streamAbort?.abort();
      recorder?.stream.getTracks().forEach((track) => track.stop());
    },

    async consumeRedrawHandoff() {
      const raw = sessionStorage.getItem(REDRAW_KEY);
      if (!raw) return;
      sessionStorage.removeItem(REDRAW_KEY);
      try {
        const data = JSON.parse(raw);
        this.setMode("image");
        this.activeId = null;
        if (data.prompt) this.input = data.prompt;
        if (data.url) this.images = [await fromUrl(data.url, data.name || "reference.png")];
        toast("已载入参考图，可直接修改提示词二创", "info");
      } catch (error) {
        this.error = error.message;
      }
    },

    imageModelLabel(item) {
      if (!item) return "";
      return item.display_name ? `${item.id}（${item.display_name}）` : item.id;
    },

    async loadQuota() {
      if (session.get()?.role !== "admin") return;
      try {
        this.quota = (await api("/api/accounts/summary")).quota;
      } catch (error) {
        toast(error.message);
      }
    },

    get active() {
      return this.loaded[this.activeId];
    },

    get messages() {
      return this.active ? this.active.messages : [];
    },

    get waiting() {
      return this.loading && this.messages.at(-1)?.role === "user";
    },

    get canSend() {
      if (this.loading) return false;
      if (this.mode === "chat") return Boolean(this.input.trim() || this.images.length);
      if (this.type === "transcription") return Boolean(this.audio);
      return Boolean(this.input.trim());
    },

    get placeholder() {
      if (this.replyContext) return "输入对模型反问的回复或补充说明...";
      return { chat: this.webSearch ? "搜索网络并提问" : "输入问题（支持多轮上下文与拖入图片）", image: this.images.length ? "描述如何修改参考图（可拖拽图片到此）" : "描述想要生成的画面（可拖拽参考图到此）", speech: "输入要合成的文本" }[this.type];
    },

    get settingsLabel() {
      return `${this.settings.ratio} · ${this.settings.count} 张`;
    },

    setMode(mode) {
      this.mode = mode;
      this.setType(creationModes.find((item) => item.value === mode).types[0]);
    },

    setType(type) {
      this.type = type;
      this.model = type === "image" ? (this.imageModels[0]?.id || "gpt-image-2.6-sunburst") : "auto";
      this.webSearch = false;
      this.error = "";
      this.replyContext = null;
      if (this.mode === "voice") this.images = [];
    },

    async select(id) {
      try {
        const record = await api(`/api/conversations/${id}`);
        this.loaded[id] = record;
        this.activeId = id;
        const foundMode = creationModes.find((m) => m.types.includes(record.type));
        if (foundMode) {
          this.mode = foundMode.value;
          this.type = record.type;
          if (record.model) this.model = record.model;
        }
        this.error = "";
        this.sideOpen = false;
        this.poll(id);
      } catch (error) {
        this.error = error.message;
      }
    },

    newRecord() {
      this.activeId = null;
      this.replyContext = null;
      this.error = "";
      this.sideOpen = false;
    },

    startRename(item) {
      this.renamingId = item.id;
      this.renameTitle = item.title;
    },

    async commitRename(item) {
      if (this.renamingId !== item.id) return;
      const next = this.renameTitle.trim();
      this.renamingId = null;
      if (!next || next === item.title) return;
      try {
        await api(`/api/conversations/${item.id}`, { method: "PATCH", body: { title: next } });
        item.title = next;
        if (this.loaded[item.id]) this.loaded[item.id].title = next;
      } catch (error) {
        toast(error.message);
      }
    },

    async remove(item) {
      if (!await confirmDialog({ title: "删除记录", text: `确定删除「${item.title}」吗？`, ok: "删除" })) return;
      try {
        await api(`/api/conversations/${item.id}`, { method: "DELETE" });
        this.list = this.list.filter((entry) => entry.id !== item.id);
        if (this.activeId === item.id) this.activeId = null;
      } catch (error) {
        toast(error.message);
      }
    },

    async clearAll() {
      if (!await confirmDialog({ title: "清空记录", text: "删除全部创作记录，此操作无法撤销。", ok: "全部删除" })) return;
      try {
        await api("/api/conversations", { method: "DELETE" });
        this.list = [];
        this.activeId = null;
        this.sideOpen = false;
      } catch (error) {
        toast(error.message);
      }
    },

    /** 更新本地记录并同步保存。 */
    async save(id, changes) {
      if (!this.loaded[id]) return;
      Object.assign(this.loaded[id], changes);
      await api(`/api/conversations/${id}`, { method: "PATCH", body: changes });
    },

    async begin(type, model, title, content, extra) {
      const turn = [{ role: "user", content }];
      if (this.active) {
        const messages = [...this.active.messages, ...turn];
        await this.save(this.activeId, { messages });
        return { id: this.activeId, messages, turn };
      }
      const created = await api("/api/conversations", { method: "POST", body: { title: title.slice(0, 30), type, model, messages: turn, extra } });
      this.loaded[created.id] = created;
      this.list.unshift({ id: created.id, title: created.title, type });
      this.activeId = created.id;
      return { id: created.id, messages: turn, turn };
    },

    onDragEnter() {
      if (this.mode === "voice") return;
      dragDepth++;
      this.dragOver = true;
    },

    onDragLeave() {
      dragDepth = Math.max(0, dragDepth - 1);
      if (dragDepth === 0) this.dragOver = false;
    },

    onDrop(event) {
      dragDepth = 0;
      this.dragOver = false;
      if (this.mode === "voice") return;
      const files = [...(event.dataTransfer?.files || [])].filter((f) => f.type.startsWith("image/"));
      if (files.length) this.addImages(files);
    },

    async addImages(files) {
      this.error = "";
      try {
        const images = await Promise.all([...files].map(async (file) => {
          if (!file.type.startsWith("image/")) throw new Error(`${file.name} 不是图片文件`);
          if (file.size > 10 * 1024 * 1024) throw new Error(`${file.name} 超过 10MB`);
          return { id: uid(), name: file.name, url: await readDataUrl(file), file };
        }));
        this.images.push(...images);
      } catch (error) {
        this.error = error.message;
      }
    },

    paste(event) {
      if (this.mode === "voice" || !event.clipboardData.files.length) return;
      event.preventDefault();
      this.addImages(event.clipboardData.files);
    },

    stopStream() {
      streamAbort?.abort();
    },

    send() {
      if (!this.canSend) return;
      if (this.mode === "image") {
        let prompt = this.input.trim();
        const displayPrompt = prompt;
        if (this.replyContext) {
          prompt = `[上一轮我的请求]\n${this.replyContext.originalPrompt}\n\n[你上一轮的反问/提示]\n${this.replyContext.question}\n\n[我的回答与补充]\n${prompt}`;
          this.replyContext = null;
        }
        return this.runImageTurn(prompt, displayPrompt, this.model, this.settings, this.images);
      }
      if (this.type === "speech") return this.sendSpeech();
      if (this.type === "transcription") return this.sendTranscription();
      return this.sendChat();
    },

    async sendChat() {
      const extra = { web_search: this.webSearch, reasoning_effort: this.effort, account_type: this.accountType };
      const body = {
        model: this.model,
        stream: true,
        ...(this.effort && { reasoning: { effort: this.effort } }),
        ...(this.webSearch && { tools: [{ type: "web_search" }] }),
        ...(this.accountType !== "auto" && { account_type: this.accountType }),
        ...(this.forceSwitch && { force_switch_account: true }),
      };
      this.loading = true;
      this.streaming = true;
      this.error = "";
      streamAbort = new AbortController();
      let id, base, output = "", shown = "", rafId = 0, streamDone = false;
      const drain = () => {
        if (shown.length < output.length) {
          const backlog = output.length - shown.length;
          const step = backlog > 360 ? 18 : backlog > 120 ? 8 : 3;
          shown = output.slice(0, shown.length + step);
          if (this.loaded[id]) this.loaded[id].messages = [...base, { role: "assistant", content: shown }];
          rafId = requestAnimationFrame(drain);
        } else {
          rafId = 0;
        }
      };
      try {
        ({ id, messages: base } = await this.begin("chat", this.model, this.input || "图片提问", userContent(this.input, this.images), extra));
        this.input = "";
        this.images = [];
        this.forceSwitch = false;
        // 携带最近 20 条多轮上下文（过滤非文本/非图片任务占位项）
        const historyInput = base.slice(-20).filter((m) => m.role === "user" || typeof m.content === "string").map((m) => ({ role: m.role, content: m.content }));
        await api.stream("/v1/responses", { ...body, input: historyInput }, (event) => {
          if (event.type !== "response.output_text.delta") return;
          output += event.delta;
          if (!rafId) rafId = requestAnimationFrame(drain);
        }, streamAbort.signal);
        streamDone = true;
        cancelAnimationFrame(rafId);
        await this.save(id, { messages: [...base, { role: "assistant", content: output }] });
      } catch (error) {
        cancelAnimationFrame(rafId);
        if (error.name === "AbortError") {
          if (id && output) await this.save(id, { messages: [...base, { role: "assistant", content: output }] });
        } else {
          this.error = error.message;
          if (id && !output) await this.save(id, { messages: [...base, { role: "assistant", content: error.message }] });
        }
      } finally {
        if (!streamDone) cancelAnimationFrame(rafId);
        this.streaming = false;
        this.loading = false;
        streamAbort = null;
      }
    },

    async sendSpeech() {
      const { input, voice, format } = this;
      this.loading = true;
      this.error = "";
      let id, base;
      try {
        ({ id, messages: base } = await this.begin("speech", voice, input, input, { voice, format }));
        this.input = "";
        const blob = await api.blob("/v1/audio/speech", { method: "POST", body: { input, voice, response_format: format } });
        await this.save(id, { messages: [...base, { role: "assistant", content: [{ type: "audio", url: await readDataUrl(blob), format }] }] });
      } catch (error) {
        this.error = error.message;
        if (id) await this.save(id, { messages: [...base, { role: "assistant", content: `合成失败：${error.message}` }] });
      } finally {
        this.loading = false;
      }
    },

    async sendTranscription() {
      const file = this.audio;
      const form = new FormData();
      form.append("file", file);
      form.append("model", "gpt-transcribe");
      this.loading = true;
      this.error = "";
      let id, base;
      try {
        ({ id, messages: base } = await this.begin("transcription", "gpt-transcribe", file.name, [{ type: "audio_file", name: file.name, size: file.size }], {}));
        this.audio = null;
        const { text } = await api("/v1/audio/transcriptions", { method: "POST", body: form });
        await this.save(id, { messages: [...base, { role: "assistant", content: text }] });
      } catch (error) {
        this.error = error.message;
        if (id) await this.save(id, { messages: [...base, { role: "assistant", content: `转写失败：${error.message}` }] });
      } finally {
        this.loading = false;
      }
    },

    pickAudio(event) {
      this.audio = event.target.files[0];
      this.error = "";
      event.target.value = "";
    },

    async startRecording() {
      this.error = "";
      try {
        const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
        const chunks = [];
        recorder = new MediaRecorder(stream);
        recorder.ondataavailable = (event) => chunks.push(event.data);
        recorder.onstop = () => {
          stream.getTracks().forEach((track) => track.stop());
          const blob = new Blob(chunks, { type: recorder.mimeType });
          this.audio = new File([blob], `录音-${dayjs().format("MMDD-HHmmss")}.webm`, { type: blob.type });
          this.recording = false;
        };
        recorder.start();
        this.recording = true;
      } catch (error) {
        this.error = error.message;
      }
    },

    stopRecording() {
      recorder.stop();
    },

    async submitImage(prompt, model, settings, refs, historyId, turnId) {
      const clientTaskId = uid();
      if (!refs.length) return api("/api/tasks/image-generation", { method: "POST", body: { prompt, history_id: historyId, turn_id: turnId, model, size: sizeOf(settings), n: 1, client_task_id: clientTaskId } });
      const form = new FormData();
      refs.forEach((image) => form.append("image", image.file));
      form.append("prompt", prompt);
      if (historyId) form.append("history_id", historyId);
      if (turnId) form.append("turn_id", turnId);
      form.append("model", model);
      form.append("size", sizeOf(settings));
      form.append("client_task_id", clientTaskId);
      form.append("n", 1);
      return api("/api/tasks/image-edit", { method: "POST", body: form });
    },

    async runImageTurn(prompt, displayPrompt, model, settings, refs) {
      const turn = { prompt: displayPrompt || prompt, model, settings: { ...settings }, references: refs.map(({ id, name, url }) => ({ id, name, url })) };
      const extra = { image_settings: turn.settings };
      this.loading = true;
      this.error = "";
      let id, base, parts = [];
      const assistant = (content) => ({ role: "assistant", content, image_turn: turn });
      try {
        ({ id, messages: base } = await this.begin("image", model, displayPrompt || prompt, userContent(displayPrompt || prompt, refs), extra));
        this.input = "";
        this.images = [];
        const first = await this.submitImage(prompt, model, settings, refs);
        const tasks = [first, ...await Promise.all(Array.from({ length: settings.count - 1 }, () => this.submitImage(prompt, model, settings, refs, first.history_id || first.id, first.turn_id || first.id)))];
        const ids = tasks.map((task) => String(task.id));
        parts = tasks.map((task, index) => imagePart(task, index + 1, tasks.length, settings.ratio));
        await this.save(id, { messages: [...base, assistant(parts)], extra: { ...extra, image_task_ids: ids } });
        await this.poll(id);
      } catch (error) {
        this.error = error.message;
        if (id) await this.save(id, { messages: [...base, assistant(parts.length ? parts.map((part) => running(part) ? { ...part, status: "error", error: error.message } : part) : `生成失败：${error.message}`)] });
      } finally {
        this.loading = false;
      }
    },

    async cancelTask(part) {
      try {
        await api("/api/tasks/cancel", { method: "POST", body: { ids: [Number(part.task_id)] } });
        part.status = "canceled";
        part.error = "任务已取消";
        if (this.activeId) await this.save(this.activeId, { messages: this.loaded[this.activeId].messages });
      } catch (error) {
        toast(error.message);
      }
    },

    async upscalePart(messageIndex, part, target) {
      const rel = relFromUrl(part.url);
      if (!rel) return toast("无法定位该图片路径");
      this.upscalingId = part.task_id;
      try {
        const { item } = await api("/api/images/upscale", { method: "POST", body: { path: rel, target } });
        toast(`超分 ${target.toUpperCase()} 完成（${item.width}×${item.height} · ${item.engine}）`, "success");
        part.url = item.url;
        if (this.activeId) await this.save(this.activeId, { messages: this.loaded[this.activeId].messages });
      } catch (error) {
        toast(error.message);
      } finally {
        this.upscalingId = "";
      }
    },

    async publishUrl(url, prompt) {
      const rel = relFromUrl(url);
      if (!rel) return toast("无法发布外部图片");
      try {
        await api("/api/gallery/publish", { method: "POST", body: { image_rel: rel, prompt: prompt || "" } });
        toast("已发布到公共画廊", "success");
      } catch (error) {
        toast(error.message);
      }
    },

    async replyToRefusal(turn, question) {
      try {
        this.setMode("image");
        this.model = turn.model;
        this.settings = { ...turn.settings };
        this.images = await Promise.all((turn.references || []).map((ref) => fromUrl(ref.url, ref.name)));
        this.replyContext = { originalPrompt: turn.prompt, question };
      } catch (error) {
        this.error = error.message;
      }
    },

    cancelReply() {
      this.replyContext = null;
      this.images = [];
    },

    isQuotaError: (msg) => /额度|quota|402/i.test(msg || ""),

    /** 轮询会话里未结束的生图任务直到全部结束；离开页面时停止，回到会话后由 select 接着轮询。 */
    async poll(id) {
      if (this.polling.has(id)) return;
      this.polling.add(id);
      try {
        while (!this.gone) {
          const ids = this.loaded[id]?.messages?.flatMap((message) => this.parts(message, "image_task")).filter(running).map((part) => part.task_id) || [];
          if (!ids.length) break;
          await sleep(2000);
          if (this.gone) break;
          const found = new Map((await api(`/api/tasks?ids=${ids}`)).items.map((task) => [String(task.id), task]));
          const messages = this.loaded[id].messages.map((message) => this.parts(message, "image_task").some((part) => found.has(part.task_id)) ? { ...message, content: message.content.map((part) => found.has(part.task_id) ? imagePart(found.get(part.task_id), part.index, part.total, part.ratio) : part) } : message);
          await this.save(id, { messages });
        }
        this.loadQuota();
      } catch (error) {
        this.error = error.message;
      } finally {
        this.polling.delete(id);
      }
    },

    async retryTask(messageIndex, failed, turn) {
      if (retrying.has(failed.task_id)) return;
      retrying.add(failed.task_id);
      const id = this.activeId;
      this.loading = true;
      this.error = "";
      const replace = (taskId, part) => this.save(id, { messages: this.loaded[id].messages.map((message, index) => index === messageIndex ? { ...message, content: message.content.map((item) => item.task_id === taskId ? part : item) } : message) });
      try {
        const previous = (await api(`/api/tasks?ids=${failed.task_id}`)).items[0];
        const refs = await Promise.all(turn.references.map((ref) => fromUrl(ref.url, ref.name)));
        let part = imagePart(await this.submitImage(turn.prompt, turn.model, turn.settings, refs, previous?.history_id || previous?.id, previous?.turn_id || previous?.id), failed.index, failed.total, failed.ratio);
        await replace(failed.task_id, part);
        while (!this.gone && running(part)) {
          await sleep(2000);
          if (this.gone) break;
          const next = imagePart((await api(`/api/tasks?ids=${part.task_id}`)).items[0], failed.index, failed.total, failed.ratio);
          await replace(part.task_id, next);
          part = next;
        }
        this.loadQuota();
      } catch (error) {
        this.error = error.message;
      } finally {
        retrying.delete(failed.task_id);
        this.loading = retrying.size > 0;
      }
    },

    /** 把图片记录的提示词、参考图和设置放回输入框。 */
    async reuseTurn(turn) {
      try {
        this.setMode("image");
        this.images = await Promise.all(turn.references.map((ref) => fromUrl(ref.url, ref.name)));
        this.input = turn.prompt;
        this.model = turn.model;
        this.settings = { ...turn.settings };
      } catch (error) {
        this.error = error.message;
      }
    },

    async addToEdit(url, name, turn) {
      try {
        if (this.mode === "voice" || turn) this.setMode("image");
        this.images.push(await fromUrl(url, name));
        if (turn) {
          this.model = turn.model;
          this.settings = { ...turn.settings };
        }
      } catch (error) {
        this.error = error.message;
      }
    },

    setRatio(ratio) {
      this.settings.ratio = ratio;
    },

    text: (message) => typeof message.content === "string" ? message.content : message.content.filter((part) => part.type === "text").map((part) => part.text).join(""),
    parts: (message, type) => Array.isArray(message.content) ? message.content.filter((part) => part.type === type) : [],
    videos(message) {
      return parseVideoLinks(this.text(message));
    },
    async resolveVideo(meta) {
      if (meta.provider !== "bilibili" || meta.embed) return;
      try {
        const res = await api(`/api/video/metadata?url=${encodeURIComponent(meta.url)}`);
        meta.title = res.title;
        meta.thumb = res.thumb_url;
        meta.embed = res.embed_url;
      } catch {}
    },

    openImage(message, part) {
      const done = this.parts(message, "image_task").filter((item) => item.url);
      lightbox(done.map((item) => ({ src: item.url })), done.indexOf(part));
    },

    turnMeta(turn) {
      const { ratio, count } = turn.settings;
      return `${turn.model} · ${ratio} · ${count} 张`;
    },

    taskMeta(part) {
      if (part.status === "success") return `${((part.duration_ms || 0) / 1000).toFixed(1)}s`;
      if (part.status === "running") return `${(part.elapsed_seconds || 0).toFixed(1)}s`;
      if (part.status === "canceled") return "已取消";
      return part.status === "error" ? "生成失败" : "等待中";
    },

    lightbox,

    /** 停留在底部时跟随新内容滚动，切换记录后直接定位到底部。 */
    follow(el) {
      const changed = this.activeId !== followed;
      followed = this.activeId;
      if (!this.messages.length) return;
      if (changed || el.scrollHeight - el.scrollTop - el.clientHeight < 120) this.$nextTick(() => el.scrollTop = el.scrollHeight);
    },
  };
});

/* ---------- 页面：accounts ---------- */
/** 远程来源：key 为列表字段，items 为远程账号路径与字段，body 为导入时的请求字段。 */
const SOURCES = {
  cpa: { key: "pools", path: "/api/cpa/pools", items: "files", body: "names" },
  sub2api: { key: "servers", path: "/api/sub2api/servers", items: "accounts", body: "account_ids" },
};

const JOB_STATUS = { pending: ["排队中", "badge-info"], running: ["导入中", "badge-info"], completed: ["已完成", "badge-success"], failed: ["失败", "badge-error"] };

const importText = (data) => `新增 ${data.added} 个，跳过 ${data.skipped} 个${data.errors.length ? `，失败 ${data.errors.length} 个：${data.errors[0].error}` : ""}`;

const accountOf = (raw) => raw.access_token || raw.accessToken ? { ...raw, access_token: raw.access_token || raw.accessToken, accessToken: undefined } : null;

Alpine.data("accounts", () => {
  const timers = {};

  return {
    tab: "accounts",
    viewMode: localStorage.getItem("chatgpt2api_accounts_view") || "table",
    statuses: { 正常: "badge-success", 限流: "badge-warning", 异常: "badge-error", 禁用: "badge-neutral" },
    jobStatus: JOB_STATUS,

    setViewMode(mode) {
      this.viewMode = mode;
      localStorage.setItem("chatgpt2api_accounts_view", mode);
    },

    healthPills(item) {
      const total = (item.success || 0) + (item.fail || 0);
      const okCount = total ? Math.round((item.success / total) * 14) : 0;
      const failCount = total ? Math.min(14 - okCount, Math.round((item.fail / total) * 14)) : 0;
      return Array.from({ length: 14 }, (_, i) => ({
        i,
        cls: i < okCount ? "ok" : i < okCount + failCount ? "bad" : "",
      }));
    },

    quotaPills(item) {
      const rem = Math.max(0, item.remaining || 0);
      const maxQ = Math.max(rem, item.quota || 0, 15);
      const filled = Math.min(15, Math.round((rem / maxQ) * 15));
      return Array.from({ length: 15 }, (_, i) => ({
        i,
        cls: i < filled ? (rem <= 2 ? "warn" : "ok") : "",
      }));
    },

    exportTokens() {
      const content = this.items.map((item) => item.access_token).filter(Boolean).join("\n");
      saveBlob(new Blob([content], { type: "text/plain;charset=utf-8" }), `tokens-page-${this.page}.txt`);
    },

    summary: null,
    items: [],
    types: [],
    total: 0,
    page: 1,
    size: 10,
    query: "",
    type: "",
    status: "",
    loading: true,
    selected: [],
    busy: "",
    models: { open: false, loading: false, items: [] },
    detail: null,
    detailTab: "info",
    edit: { open: false, account: null, status: "", proxy: "", proxy_id: "", password: "", mfa_secret: "", auth_mode: "", clear_relogin_pause: false, saving: false, testing: false },
    imp: {
      open: false, method: "menu", tokens: "", session: "", codex: "", email: "", oauth: null, callback: "", starting: false, submitting: false,
      credMode: "codex", credPolicy: "auto", credProxyId: "", credBatch: false, credEmail: "", credPassword: "", credShowPass: false, credMfa: "", credLines: "",
    },
    proxyPoolItems: [],
    authServiceReady: null,
    authServiceDefaults: { default_mode: "codex", workspace_policy: "auto" },

    pools: null,
    servers: null,
    syncing: "",
    poolForm: { open: false },
    serverForm: { open: false },
    browser: { open: false, kind: "cpa", source: null, rows: [], selected: [], query: "", page: 1, size: 50, starting: false },

    _onCredJobsChanged: null,
    _onOpenCredImport: null,

    init() {
      this.loadAccounts();
      const credStore = Alpine.store("credJobs");
      credStore.sync();
      this._onCredJobsChanged = () => {
        if (this.tab === "accounts") this.loadAccounts();
      };
      this._onOpenCredImport = () => {
        this.tab = "accounts";
        this.openImport();
        this.selectImportMethod("credentials");
      };
      addEventListener("cred-jobs-changed", this._onCredJobsChanged);
      addEventListener("open-cred-import", this._onOpenCredImport);
      if (credStore.pendingReopenImport) {
        credStore.pendingReopenImport = false;
        this._onOpenCredImport();
      }
      this.$watch("tab", (tab) => {
        Object.values(timers).forEach(clearTimeout);
        tab === "accounts" ? this.loadAccounts() : this.loadSources(tab);
      });
      this.$watch("query", () => this.reload());
      this.$watch("type", () => this.reload());
      this.$watch("status", () => this.reload());
    },

    destroy() {
      Object.values(timers).forEach(clearTimeout);
      if (this._onCredJobsChanged) removeEventListener("cred-jobs-changed", this._onCredJobsChanged);
      if (this._onOpenCredImport) removeEventListener("open-cred-import", this._onOpenCredImport);
    },

    /* ---------- 账号 ---------- */
    async loadAccounts() {
      this.loading = true;
      const params = new URLSearchParams({ page: this.page, page_size: this.size, query: this.query, type: this.type, status: this.status });
      try {
        const [summary, data] = await Promise.all([api("/api/accounts/summary"), api(`/api/accounts?${params}`)]);
        Object.assign(this, { summary, items: data.items, types: data.types, total: data.total, selected: [] });
      } catch (error) {
        toast(error.message);
      } finally {
        this.loading = false;
      }
    },

    reload() {
      this.page = 1;
      this.loadAccounts();
    },

    get metrics() {
      const { total, active, limited, abnormal, disabled, quota, inflight } = this.summary;
      return [
        { label: "账号总数", icon: "users-round", value: total, meta: `禁用 ${disabled}` },
        { label: "正常账号", icon: "circle-check", value: active, meta: `限流 ${limited} · 异常 ${abnormal}` },
        { label: "剩余额度", icon: "coins", value: quota, meta: "全部账号合计" },
        { label: "进行中", icon: "activity", value: inflight, meta: "正在生成的图片" },
      ];
    },

    get abnormal() {
      return this.items.filter((item) => item.status === "异常");
    },

    get allSelected() {
      return this.items.length > 0 && this.selected.length === this.items.length;
    },

    get selectedBoundTokens() {
      const picked = new Set(this.selected);
      return this.items
        .filter((item) => picked.has(item.access_token) && (item.proxy_id || item.proxy))
        .map((item) => item.access_token);
    },

    get selectedBoundCount() {
      return this.selectedBoundTokens.length;
    },

    resetText(value) {
      if (!value) return "—";
      const seconds = dayjs(value).diff(dayjs(), "second");
      if (seconds <= 0) return "已恢复";
      const pad = (number) => String(number).padStart(2, "0");
      return `${Math.floor(seconds / 3600)}h:${pad(Math.floor(seconds % 3600 / 60))}m`;
    },

    mask: (value) => `${value.slice(0, 28)}…${value.slice(-14)}`,

    async remove(tokens, title) {
      if (!await confirmDialog({ title, text: "删除后无法恢复。", ok: "删除" })) return;
      this.busy = "delete";
      try {
        await api("/api/accounts", { method: "DELETE", body: { tokens } });
        await this.loadAccounts();
      } catch (error) {
        toast(error.message);
      } finally {
        this.busy = "";
      }
    },

    async unbindProxySelected() {
      const tokens = this.selectedBoundTokens;
      if (!tokens.length) return;
      if (!await confirmDialog({
        title: `取消所选 ${tokens.length} 个账号的代理绑定`,
        text: "清除绑定后，这些账号将不再走独立/代理池节点，改按全局代理或直连访问上游。",
        ok: "取消绑定",
        danger: false,
      })) return;
      this.busy = "unbind";
      try {
        const res = await api("/api/accounts/unbind-proxy", { method: "POST", body: { tokens } });
        toast(`已取消 ${res.unbound} 个账号的代理绑定`, "info");
        await this.loadAccounts();
      } catch (error) {
        toast(error.message);
      } finally {
        this.busy = "";
      }
    },

    async unbindProxyAll() {
      const count = this.summary?.proxy_bound || 0;
      if (!count) return;
      if (!await confirmDialog({
        title: `解绑全部 ${count} 个账号的代理`,
        text: "将清除全部账号已绑定的代理池节点与自定义代理地址，不会删除代理池中的节点。",
        ok: "全部解绑",
        danger: false,
      })) return;
      this.busy = "unbind";
      try {
        const res = await api("/api/accounts/unbind-proxy", { method: "POST", body: { all: true } });
        toast(`已取消 ${res.unbound} 个账号的代理绑定`, "info");
        await this.loadAccounts();
      } catch (error) {
        toast(error.message);
      } finally {
        this.busy = "";
      }
    },

    async queryAll() {
      this.busy = "quota";
      try {
        const data = await api("/api/accounts/quota", { method: "POST" });
        if (data.errors.length) toast(`${data.queried} 个账号已更新，${data.errors.length} 个失败：${data.errors[0].error}`);
        await this.loadAccounts();
      } catch (error) {
        toast(error.message);
      } finally {
        this.busy = "";
      }
    },

    async refreshQuota(account) {
      this.busy = account.access_token;
      try {
        await api("/api/accounts/quota/refresh", { method: "POST", body: { access_token: account.access_token } });
        await this.loadAccounts();
      } catch (error) {
        toast(error.message);
      } finally {
        this.busy = "";
      }
    },

    async loadModels(refresh) {
      this.models.open = true;
      this.models.loading = true;
      try {
        this.models.items = (await api(`/v1/models${refresh ? "?refresh=true" : ""}`)).data;
      } catch (error) {
        toast(error.message);
      } finally {
        this.models.loading = false;
      }
    },

    async openEdit(account) {
      this.edit = {
        open: true,
        account,
        status: account.status,
        proxy: account.proxy || "",
        proxy_id: account.proxy_id || "",
        password: "",
        mfa_secret: "",
        auth_mode: account.auth_mode || "",
        clear_relogin_pause: false,
        saving: false,
        testing: false,
      };
      this.loadProxyPool();
    },

    async loadProxyPool() {
      try {
        const res = await api("/api/proxies");
        this.proxyPoolItems = res.items || [];
      } catch {
        this.proxyPoolItems = [];
      }
    },

    async loadAuthServiceMeta() {
      try {
        const { config } = await api("/api/settings");
        const as = config?.auth_service || {};
        this.authServiceReady = Boolean(as.base_url && as.has_service_token);
        this.authServiceDefaults = {
          default_mode: as.default_mode || "codex",
          workspace_policy: as.workspace_policy || "auto",
        };
      } catch {
        this.authServiceReady = null;
      }
    },

    get enabledProxies() {
      return (this.proxyPoolItems || []).filter((p) => p.enabled && p.status !== "dead");
    },

    async reloginAccount(account) {
      if (!account?.email) return;
      const key = "relogin:" + account.email;
      this.busy = key;
      try {
        await api("/api/accounts/relogin", { method: "POST", body: { email: account.email } });
        toast(`${account.email} 重新登录成功`, "info");
        await this.loadAccounts();
      } catch (error) {
        toast(`重新登录失败：${error.message}`);
        await this.loadAccounts();
      } finally {
        this.busy = "";
      }
    },

    async testProxy() {
      this.edit.testing = true;
      try {
        const { result } = await api("/api/proxy/test", { method: "POST", body: { url: this.edit.proxy } });
        result.ok ? toast(`代理可用，耗时 ${result.latency_ms} ms，状态码 ${result.status}`, "info") : toast(`代理不可用：${result.error}`);
      } catch (error) {
        toast(error.message);
      } finally {
        this.edit.testing = false;
      }
    },

    async saveEdit() {
      this.edit.saving = true;
      try {
        const body = {
          access_token: this.edit.account.access_token,
          status: this.edit.status,
          proxy: this.edit.proxy,
          proxy_id: this.edit.proxy_id,
          auth_mode: this.edit.auth_mode,
          clear_relogin_pause: this.edit.clear_relogin_pause,
        };
        if (this.edit.password !== "") body.password = this.edit.password;
        if (this.edit.mfa_secret !== "") body.mfa_secret = this.edit.mfa_secret;
        await api("/api/accounts/update", { method: "POST", body });
        this.edit.open = false;
        await this.loadAccounts();
      } catch (error) {
        toast(error.message);
      } finally {
        this.edit.saving = false;
      }
    },

    /* ---------- 导入 ---------- */
    get importTitle() {
      return { menu: "导入账号", credentials: "账号密码 + 2FA 登录", oauth: "登录已有账号", token: "导入 Access Token", session: "导入 Session JSON", codex: "导入 Codex 认证 JSON", files: "导入账号 JSON 文件" }[this.imp.method];
    },

    get tokenList() {
      return this.imp.tokens.split(/\r?\n/).filter(Boolean);
    },

    openImport() {
      this.imp = {
        open: true, method: "menu", tokens: "", session: "", codex: "", email: "", oauth: null, callback: "", starting: false, submitting: false,
        credMode: this.authServiceDefaults.default_mode || "codex",
        credPolicy: this.authServiceDefaults.workspace_policy || "auto",
        credProxyId: "", credBatch: false, credEmail: "", credPassword: "", credShowPass: false, credMfa: "", credLines: "",
      };
    },

    closeImport() {
      this.imp.open = false;
      this.imp.credPassword = "";
      this.imp.credMfa = "";
      this.imp.credLines = "";
    },

    async selectImportMethod(method) {
      if (["cpa", "sub2api"].includes(method)) return this.gotoSource(method);
      this.imp.method = method;
      if (method === "credentials") {
        await Promise.all([this.loadProxyPool(), this.loadAuthServiceMeta()]);
        this.imp.credMode = this.authServiceDefaults.default_mode || "codex";
        this.imp.credPolicy = this.authServiceDefaults.workspace_policy || "auto";
      }
    },

    get parsedCredItems() {
      const valid = [];
      let invalid = 0;
      for (const rawLine of (this.imp.credLines || "").split(/\r?\n/)) {
        if (!rawLine.trim() || rawLine.trim().startsWith("#")) continue;
        let parts;
        if (rawLine.includes("----")) parts = rawLine.split("----");
        else if (rawLine.includes("\t")) parts = rawLine.split("\t");
        else if (rawLine.includes("|")) parts = rawLine.split("|");
        else {
          const first = rawLine.indexOf(":");
          if (first < 0) { invalid++; continue; }
          const rest = rawLine.slice(first + 1);
          const second = rest.indexOf(":");
          parts = second >= 0 ? [rawLine.slice(0, first), rest.slice(0, second), rest.slice(second + 1)] : [rawLine.slice(0, first), rest];
        }
        const email = (parts[0] || "").trim();
        const password = parts[1] ?? "";
        const mfa_secret = (parts[2] || "").trim();
        if (!email.includes("@") || !password) {
          invalid++;
          continue;
        }
        valid.push({ email, password, mfa_secret });
      }
      return { valid, invalid };
    },

    get canStartCredImport() {
      if (this.imp.credBatch) return this.parsedCredItems.valid.length > 0;
      return Boolean(this.imp.credEmail.trim().includes("@") && this.imp.credPassword);
    },

    async readCredTxt(event) {
      const file = event.target.files[0];
      event.target.value = "";
      if (!file) return;
      const text = await file.text();
      this.imp.credLines = [this.imp.credLines, text].filter(Boolean).join("\n");
    },

    async startCredImport() {
      const items = this.imp.credBatch
        ? this.parsedCredItems.valid
        : [{ email: this.imp.credEmail.trim(), password: this.imp.credPassword, mfa_secret: this.imp.credMfa.trim() }];
      if (!items.length) return;
      this.imp.submitting = true;
      try {
        await Alpine.store("credJobs").start({
          mode: this.imp.credMode,
          workspace_policy: this.imp.credPolicy,
          proxy_id: this.imp.credProxyId,
          items,
        });
        this.closeImport();
      } catch (error) {
        toast(error.message);
      } finally {
        this.imp.submitting = false;
      }
    },

    gotoSource(tab) {
      this.imp.open = false;
      this.tab = tab;
    },

    async submitImport(path, body) {
      this.imp.submitting = true;
      try {
        const data = await api(path, { method: "POST", body });
        this.imp.open = false;
        toast(importText(data), data.errors.length ? "error" : "info");
        await this.loadAccounts();
      } catch (error) {
        toast(error.message);
      } finally {
        this.imp.submitting = false;
      }
    },

    importTyped() {
      try {
        const { method, session, codex } = this.imp;
        if (method === "token") return this.submitImport("/api/accounts", this.tokenList.map((access_token) => ({ access_token })));
        if (method === "session") return this.submitImport("/api/accounts", [{ access_token: JSON.parse(session).accessToken }]);
        if (method === "codex") return this.submitImport("/api/accounts", [accountOf(JSON.parse(codex))]);
        return this.submitImport("/api/accounts/oauth/finish", { session_id: this.imp.oauth.session_id, callback: this.imp.callback });
      } catch (error) {
        toast(`内容格式不正确：${error.message}`);
      }
    },

    async readTxt(event) {
      const file = event.target.files[0];
      event.target.value = "";
      this.imp.tokens = [...this.tokenList, ...(await file.text()).split(/\r?\n/).filter(Boolean)].join("\n");
    },

    async readJsonFiles(event) {
      const files = [...event.target.files];
      event.target.value = "";
      try {
        const results = await Promise.all(files.map(async (file) => {
          const value = JSON.parse(await file.text());
          const list = Array.isArray(value) ? value : accountOf(value) ? [value] : value.accounts ?? value.items ?? [];
          return list.map(accountOf).filter(Boolean);
        }));
        const accounts = results.flat();
        const failed = results.filter((list) => !list.length).length;
        if (!accounts.length) return toast("所选文件中没有可导入的账号");
        if (await confirmDialog({ title: "确认导入", text: `识别到 ${accounts.length} 个账号${failed ? `，${failed} 个文件未识别` : ""}。`, ok: "导入", danger: false })) await this.submitImport("/api/accounts", accounts);
      } catch (error) {
        toast(`读取文件失败：${error.message}`);
      }
    },

    async startOAuth() {
      this.imp.starting = true;
      try {
        this.imp.oauth = await api("/api/accounts/oauth/start", { method: "POST", body: { email_hint: this.imp.email } });
        this.imp.callback = "";
        open(this.imp.oauth.authorize_url, "_blank", "noopener,noreferrer");
      } catch (error) {
        toast(error.message);
      } finally {
        this.imp.starting = false;
      }
    },

    /* ---------- 远程来源 ---------- */
    get sources() {
      return this[SOURCES[this.tab].key];
    },

    async loadSources(tab) {
      const { key, path } = SOURCES[tab];
      try {
        this[key] = (await api(path))[key];
        this.watchJobs(tab);
      } catch (error) {
        toast(error.message);
      }
    },

    watchJobs(tab) {
      clearTimeout(timers[tab]);
      if (this[SOURCES[tab].key].some((item) => ["pending", "running"].includes(item.import_job?.status))) timers[tab] = setTimeout(() => this.loadSources(tab), 1500);
    },

    progress: (job) => job.total ? Math.round(job.completed / job.total * 100) : 0,

    openSourceForm(item) {
      if (this.tab === "cpa") {
        this.poolForm = { open: true, id: item?.id ?? "", name: item?.name ?? "", base_url: item?.base_url ?? "", secret: "", show: false, saving: false };
        return;
      }
      this.serverForm = { open: true, id: item?.id ?? "", name: item?.name ?? "", base_url: item?.base_url ?? "", auth: item?.has_api_key ? "api_key" : "password", email: item?.email ?? "", password: "", api_key: "", group_id: item?.group_id ?? "", show: false, groups: null, loadingGroups: false, saving: false };
    },

    async savePool() {
      const form = this.poolForm;
      form.saving = true;
      try {
        const body = { name: form.name, base_url: form.base_url, ...(form.secret && { secret_key: form.secret }) };
        this.pools = (await api(form.id ? `/api/cpa/pools/${form.id}` : "/api/cpa/pools", { method: "POST", body })).pools;
        form.open = false;
      } catch (error) {
        toast(error.message);
      } finally {
        form.saving = false;
      }
    },

    async saveServer() {
      const form = this.serverForm;
      const password = form.auth === "password";
      form.saving = true;
      try {
        const body = form.id
          ? { name: form.name, base_url: form.base_url, group_id: form.group_id, ...(password ? { email: form.email, api_key: "", ...(form.password && { password: form.password }) } : { email: "", password: "", ...(form.api_key && { api_key: form.api_key }) }) }
          : { name: form.name, base_url: form.base_url, group_id: form.group_id, email: password ? form.email : "", password: password ? form.password : "", api_key: password ? "" : form.api_key };
        this.servers = (await api(form.id ? `/api/sub2api/servers/${form.id}` : "/api/sub2api/servers", { method: "POST", body })).servers;
        form.open = false;
      } catch (error) {
        toast(error.message);
      } finally {
        form.saving = false;
      }
    },

    async loadGroups() {
      const form = this.serverForm;
      form.loadingGroups = true;
      try {
        const { groups } = await api(`/api/sub2api/servers/${form.id}/groups`);
        if (!groups.length) toast("对方服务没有配置分组", "info");
        form.groups = groups.length ? groups : null;
      } catch (error) {
        toast(error.message);
      } finally {
        form.loadingGroups = false;
      }
    },

    groupLabel: (group) => `${group.name || `分组 ${group.id}`}${group.platform ? `（${group.platform}）` : ""}${group.account_count ? ` · ${group.active_account_count}/${group.account_count}` : ""}`,

    async removeSource(item) {
      if (!await confirmDialog({ title: "删除连接", text: `删除「${item.name || item.base_url}」后，已导入的账号不受影响。`, ok: "删除" })) return;
      const { key, path } = SOURCES[this.tab];
      try {
        this[key] = (await api(`${path}/${item.id}`, { method: "DELETE" }))[key];
      } catch (error) {
        toast(error.message);
      }
    },

    async browse(item) {
      this.syncing = item.id;
      try {
        this.browser = { open: false, kind: this.tab, source: item, rows: [], total: 0, selected: [], query: "", page: 1, size: 50, starting: false };
        if (this.tab === "cpa") this.browser.rows = (await api(`/api/cpa/pools/${item.id}/files`)).files.map((file) => ({ key: file.name, title: file.email || file.name, meta: file.name }));
        else await this.loadBrowser();
        this.browser.open = true;
      } catch (error) {
        toast(error.message);
      } finally {
        this.syncing = "";
      }
    },

    /** Sub2API 账号太多，按页向对方服务读取；CPA 文件少，一次读完后本地筛选。 */
    async loadBrowser() {
      const { source, page, size, query } = this.browser;
      const { accounts, total } = await api(`/api/sub2api/servers/${source.id}/accounts?page=${page}&size=${size}&search=${encodeURIComponent(query)}`);
      const rows = accounts.map((account) => ({ key: String(account.id), title: account.email || account.name || account.id, meta: `ID ${account.id}${account.expires_at ? ` · ${dayjs(account.expires_at).format("YYYY-MM-DD HH:mm")} 过期` : ""}`, plan: account.plan_type, status: account.status }));
      Object.assign(this.browser, { rows, total });
    },

    async reloadBrowser() {
      if (this.browser.kind === "cpa") return;
      try {
        await this.loadBrowser();
      } catch (error) {
        toast(error.message);
      }
    },

    get browserTotal() {
      return this.browser.kind === "cpa" ? this.browserRows.length : this.browser.total;
    },

    get browserRows() {
      if (this.browser.kind !== "cpa") return this.browser.rows;
      const query = this.browser.query.toLowerCase();
      return this.browser.rows.filter((row) => `${row.title} ${row.meta} ${row.plan ?? ""}`.toLowerCase().includes(query));
    },

    get browserPage() {
      if (this.browser.kind !== "cpa") return this.browser.rows;
      const { page, size } = this.browser;
      return this.browserRows.slice((page - 1) * size, page * size);
    },

    get browserAll() {
      return this.browserRows.length > 0 && this.browserRows.every((row) => this.browser.selected.includes(row.key));
    },

    toggleBrowserAll() {
      const keys = this.browserRows.map((row) => row.key);
      this.browser.selected = this.browserAll ? this.browser.selected.filter((key) => !keys.includes(key)) : [...new Set([...this.browser.selected, ...keys])];
    },

    async startSourceImport(all) {
      const { kind, source, selected, query } = this.browser;
      const { key, path, body } = SOURCES[kind];
      this.browser.starting = true;
      try {
        const { import_job } = await api(`${path}/${source.id}/import`, { method: "POST", body: all ? { all: true, search: query } : { [body]: selected } });
        this[key] = this[key].map((item) => item.id === source.id ? { ...item, import_job } : item);
        this.browser.open = false;
        this.watchJobs(kind);
      } catch (error) {
        toast(error.message);
      } finally {
        this.browser.starting = false;
      }
    },
  };
});

/* ---------- 页面：keys ---------- */
function defaultKeyQuotas(quotas) {
  const result = {};
  for (const { key } of QUOTA_FIELDS) {
    const b = quotas?.[key] || { quota: 0, used: 0, unlimited: true };
    result[key] = { quota: b.quota || 0, input: b.quota || 0, used: b.used || 0, unlimited: b.unlimited !== false, reset: false };
  }
  return result;
}

const KEY_IMAGE_MODES = [
  ["native", "原生直出"],
  ["upscale_auto", "按尺寸自动超分"],
  ["upscale_2k", "超分 2K"],
  ["upscale_4k", "超分 4K"],
];

Alpine.data("keys", () => ({
  quotaFields: QUOTA_FIELDS,
  imageModes: KEY_IMAGE_MODES,
  section: "keys",
  items: [],
  groups: [],
  availableModels: [],
  loading: true,
  query: "",
  groupFilter: "",
  page: 1,
  size: 20,
  reveal: { open: false, id: "", name: "", key: "", nextKey: "", busy: false },
  form: { open: false, id: "", name: "", key: "", account_tier: "free", group_id: "", plan: ["free"], route: ["web"], modes: {}, quotas: defaultKeyQuotas(), error: "", saving: false },
  groupForm: { open: false, id: "", name: "", description: "", image_mode: "native", models: [], plan: [], route: [], error: "", saving: false },

  async init() {
    await this.load();
  },

  async load() {
    try {
      const [usersRes, groupsRes, modelsRes] = await Promise.all([
        api("/api/auth/users"),
        api("/api/auth/groups"),
        api("/v1/models").catch(() => ({ data: [] })),
      ]);
      this.items = usersRes.items || [];
      this.groups = groupsRes.items || [];
      this.availableModels = (modelsRes.data || []).map((m) => m.id);
    } catch (error) {
      toast(error.message);
    } finally {
      this.loading = false;
    }
  },

  imageModeLabel(mode) {
    return ({ native: "原生直出", upscale_auto: "按尺寸自动超分", upscale_2k: "超分 2K", upscale_4k: "超分 4K" })[mode || "native"] || "原生直出";
  },

  imageModeTone(mode) {
    return ({ upscale_2k: "badge-info", upscale_4k: "badge-warning", upscale_auto: "badge-success" })[mode] || "";
  },

  imageModeDesc(mode) {
    return ({
      native: "透传请求给上游原生出图，不触发本地超分。",
      upscale_auto: "按请求 size 自动决定：请求 2K 级走超分 2K，请求 4K 级走超分 4K，其余原生直出。",
      upscale_2k: "无论请求尺寸如何，出图后一律经超分引擎升至 2K。",
      upscale_4k: "无论请求尺寸如何，出图后一律经超分引擎升至 4K。",
    })[mode || "native"] || "";
  },

  groupPermissionText(g) {
    const planLabel = { free: "Free", plus: "Plus", team: "Team", pro: "Pro" };
    const routeLabel = { web: "Web", codex: "Codex" };
    const parts = [];
    if (g.plan?.length) parts.push(g.plan.map((v) => planLabel[v] || v).join("/"));
    if (g.route?.length) parts.push(g.route.map((v) => routeLabel[v] || v).join("/"));
    return parts.length ? parts.join(" · ") : "沿用密钥";
  },

  get filtered() {
    const q = this.query.trim().toLowerCase();
    return this.items.filter((item) => {
      if (this.groupFilter === "__none__" && item.group_id) return false;
      if (this.groupFilter && this.groupFilter !== "__none__" && item.group_id !== this.groupFilter) return false;
      if (!q) return true;
      return (item.name || "").toLowerCase().includes(q)
        || (item.key || "").toLowerCase().includes(q)
        || (item.group_name || "").toLowerCase().includes(q);
    });
  },

  get paged() {
    return this.filtered.slice((this.page - 1) * this.size, this.page * this.size);
  },

  quotaSummary(quotas, kind) {
    if (!quotas) return "∞ / ∞ / ∞";
    return ["daily", "monthly", "total"].map((p) => {
      const b = quotas[`${kind}_${p}`];
      if (!b || b.unlimited) return "∞";
      return `${b.used}/${b.quota}`;
    }).join(" · ");
  },

  previewQuota(key) {
    const row = this.form.quotas[key];
    const mode = this.form.modes[key] || "set";
    const delta = Number(row.input) || 0;
    return mode === "add" ? Math.max(0, (row.quota || 0) + delta) : Math.max(0, delta);
  },

  openForm(item) {
    const quotas = defaultKeyQuotas(item?.quotas);
    const modes = Object.fromEntries(QUOTA_FIELDS.map(({ key }) => [key, "set"]));
    this.form = {
      open: true,
      id: item?.id ?? "",
      name: item?.name ?? "",
      key: item?.key ?? "",
      account_tier: item?.account_tier || "free",
      group_id: item?.group_id ?? "",
      plan: item?.plan?.length ? [...item.plan] : ["free"],
      route: item?.route?.length ? [...item.route] : ["web"],
      modes,
      quotas,
      error: "",
      saving: false,
    };
  },

  openGroupForm(g) {
    this.groupForm = {
      open: true,
      id: g?.id ?? "",
      name: g?.name ?? "",
      description: g?.description ?? "",
      image_mode: g?.image_mode || "native",
      models: g?.models?.length ? [...g.models] : [],
      plan: g?.plan?.length ? [...g.plan] : [],
      route: g?.route?.length ? [...g.route] : [],
      error: "",
      saving: false,
    };
  },

  async saveGroup() {
    this.groupForm.saving = true;
    this.groupForm.error = "";
    try {
      const body = {
        name: this.groupForm.name,
        description: this.groupForm.description,
        image_mode: this.groupForm.image_mode,
        models: this.groupForm.models || [],
        plan: this.groupForm.plan || [],
        route: this.groupForm.route || [],
      };
      const res = await api(this.groupForm.id ? `/api/auth/groups/${this.groupForm.id}` : "/api/auth/groups", { method: "POST", body });
      this.groups = res.items || [];
      this.items = (await api("/api/auth/users")).items || [];
      this.groupForm.open = false;
    } catch (error) {
      this.groupForm.error = error.message;
    } finally {
      this.groupForm.saving = false;
    }
  },

  async toggleGroup(g, enabled) {
    try {
      this.groups = (await api(`/api/auth/groups/${g.id}`, { method: "POST", body: { enabled } })).items || [];
    } catch (error) {
      toast(error.message);
      await this.load();
    }
  },

  async removeGroup(g) {
    if (!await confirmDialog({ title: "删除分组", text: `删除「${g.name}」后，已绑定该分组的密钥将自动解绑并恢复为原生直出。`, ok: "删除" })) return;
    try {
      this.groups = (await api(`/api/auth/groups/${g.id}`, { method: "DELETE" })).items || [];
      this.items = (await api("/api/auth/users")).items || [];
    } catch (error) {
      toast(error.message);
    }
  },

  async openReveal(item) {
    this.reveal = { open: true, id: item.id, name: item.name, key: item.key, nextKey: "", busy: false };
    try {
      const res = await api(`/api/auth/users/${item.id}/key`);
      if (res.key) this.reveal.key = res.key;
    } catch {}
  },

  async regenerateKey() {
    if (!await confirmDialog({ title: "轮换密钥", text: "旧密钥将立即失效，确定生成或替换为新密钥吗？", ok: "确认轮换" })) return;
    this.reveal.busy = true;
    try {
      const res = await api(`/api/auth/users/${this.reveal.id}/regenerate`, { method: "POST", body: { key: this.reveal.nextKey.trim() } });
      this.reveal.key = res.key;
      this.reveal.nextKey = "";
      this.items = res.items;
      toast("密钥已更新，请及时复制保存", "success");
    } catch (error) {
      toast(error.message);
    } finally {
      this.reveal.busy = false;
    }
  },

  async save() {
    this.form.saving = true;
    this.form.error = "";
    try {
      const body = {
        name: this.form.name,
        account_tier: this.form.account_tier,
        group_id: this.form.group_id || "",
        plan: this.form.plan,
        route: this.form.route,
      };
      if (this.form.key.trim()) body.key = this.form.key.trim();
      for (const { key } of QUOTA_FIELDS) {
        const row = this.form.quotas[key];
        body[`${key}_unlimited`] = Boolean(row.unlimited);
        body[`${key}_quota`] = this.form.id ? this.previewQuota(key) : Math.max(0, Number(row.input) || 0);
        if (this.form.id && row.reset) body[`reset_${key}_used`] = true;
      }
      this.items = (await api(this.form.id ? `/api/auth/users/${this.form.id}` : "/api/auth/users", { method: "POST", body })).items;
      this.groups = (await api("/api/auth/groups")).items || [];
      this.form.open = false;
    } catch (error) {
      this.form.error = error.message;
    } finally {
      this.form.saving = false;
    }
  },

  async toggle(item, enabled) {
    try {
      this.items = (await api(`/api/auth/users/${item.id}`, { method: "POST", body: { enabled } })).items;
    } catch (error) {
      toast(error.message);
      await this.load();
    }
  },

  async remove(item) {
    if (!await confirmDialog({ title: "删除密钥", text: `删除「${item.name || item.key}」后，使用它的调用会立即失效。`, ok: "删除" })) return;
    try {
      this.items = (await api(`/api/auth/users/${item.id}`, { method: "DELETE" })).items;
      this.groups = (await api("/api/auth/groups")).items || [];
    } catch (error) {
      toast(error.message);
    }
  },
}));

/* ---------- 页面：gallery ---------- */
Alpine.data("gallery", () => {
  let pressTimer, pressFired = false;

  return {
    items: [],
    storage: null,
    owners: [],
    allTags: [],
    publishedMap: {},
    loading: true,
    busy: "",
    range: [],
    owner: "",
    query: "",
    selectedTags: [],
    pressingTag: "",
    view: "card",
    page: 1,
    size: 12,
    selected: [],
    byDate: { open: false, date: "" },
    cleanup: { open: false, target: 500, preview: null },
    tagModal: { open: false, item: null, input: "" },

    init() {
      this.load();
    },

    get filters() {
      const [start_date, end_date] = this.range;
      return { start_date, end_date, owner: this.owner, query: this.query.trim(), tags: this.selectedTags.join(",") };
    },

    get filtered() {
      return Boolean(this.range.length || this.owner || this.query.trim() || this.selectedTags.length);
    },

    get paged() {
      return this.items.slice((this.page - 1) * this.size, this.page * this.size);
    },

    get pageSelected() {
      return this.paged.length > 0 && this.paged.every((item) => this.selected.includes(item.rel));
    },

    get allSelected() {
      return this.items.length > 0 && this.items.every((item) => this.selected.includes(item.rel));
    },

    async load() {
      this.loading = true;
      try {
        const params = new URLSearchParams(Object.entries(this.filters).filter(([, value]) => value));
        const [list, storage, owners, tags] = await Promise.all([
          api(`/api/images?${params}`),
          api("/api/images/storage"),
          api("/api/images/owners").catch(() => ({ items: [] })),
          api("/api/images/tags").catch(() => ({ items: [] })),
        ]);
        this.items = list.items;
        this.storage = storage;
        this.owners = owners.items || [];
        this.allTags = tags.items || [];
        this.selected = this.selected.filter((rel) => list.items.some((item) => item.rel === rel));
        this.page = 1;
        if (this.items.length) {
          api("/api/gallery/published/batch", { method: "POST", body: { image_rels: this.items.map((i) => i.rel) } })
            .then((res) => this.publishedMap = res.items || {}).catch(() => {});
        } else {
          this.publishedMap = {};
        }
      } catch (error) {
        toast(error.message);
      } finally {
        this.loading = false;
      }
    },

    async run(name, task) {
      this.busy = name;
      try {
        await task();
      } catch (error) {
        toast(error.message);
      } finally {
        this.busy = "";
      }
    },

    toggleFilterTag(tag) {
      if (pressFired) { pressFired = false; return; }
      this.selectedTags = this.selectedTags.includes(tag) ? this.selectedTags.filter((t) => t !== tag) : [...this.selectedTags, tag];
      this.load();
    },

    startPressTag(tag) {
      pressFired = false;
      this.pressingTag = tag;
      clearTimeout(pressTimer);
      pressTimer = setTimeout(async () => {
        pressFired = true;
        this.pressingTag = "";
        if (!await confirmDialog({ title: "全局删除标签", text: `确定从所有图片中移除标签「${tag}」吗？`, ok: "全局删除" })) return;
        await this.run("tag", async () => {
          await api(`/api/images/tags/${encodeURIComponent(tag)}`, { method: "DELETE" });
          this.selectedTags = this.selectedTags.filter((t) => t !== tag);
          await this.load();
        });
      }, 800);
    },

    cancelPressTag() {
      clearTimeout(pressTimer);
      this.pressingTag = "";
    },

    openTagEditor(item) {
      this.tagModal = { open: true, item, input: "" };
    },

    async addItemTag() {
      const tag = this.tagModal.input.trim();
      const item = this.tagModal.item;
      if (!tag || !item) return;
      const next = [...new Set([...(item.tags || []), tag])];
      await this.updateItemTags(item, next);
      this.tagModal.input = "";
    },

    async toggleItemTag(item, tag) {
      if (!item) return;
      const cur = item.tags || [];
      const next = cur.includes(tag) ? cur.filter((t) => t !== tag) : [...cur, tag];
      await this.updateItemTags(item, next);
    },

    async removeItemTag(item, tag) {
      await this.updateItemTags(item, (item.tags || []).filter((t) => t !== tag));
    },

    async updateItemTags(item, tags) {
      try {
        const res = await api("/api/images/tags", { method: "POST", body: { path: item.rel, tags } });
        item.tags = res.tags;
        const t = await api("/api/images/tags").catch(() => null);
        if (t?.items) this.allTags = t.items;
      } catch (error) {
        toast(error.message);
      }
    },

    redraw: handoffRedraw,

    upscale(item, target) {
      this.run(`upscale:${item.rel}`, async () => {
        const res = await api("/api/images/upscale", { method: "POST", body: { path: item.rel, target } });
        toast(`超分 ${target.toUpperCase()} 完成（${res.item.width}×${res.item.height} · ${res.item.engine}）`, "success");
        await this.load();
      });
    },

    publish(item) {
      this.run(`publish:${item.rel}`, async () => {
        await api("/api/gallery/publish", { method: "POST", body: { image_rel: item.rel, prompt: item.prompt || "" } });
        this.publishedMap[item.rel] = { status: "visible" };
        toast("已发布到公共画廊", "success");
      });
    },

    toggle(rels, checked) {
      this.selected = checked ? [...new Set([...this.selected, ...rels])] : this.selected.filter((rel) => !rels.includes(rel));
    },

    preview(item) {
      lightbox(this.items.map((row) => ({ src: row.url, thumb: row.thumbnail_url, meta: `${fmtBytes(row.size)} · ${row.width} × ${row.height}` })), this.items.indexOf(item));
    },

    download(item) {
      this.run(`download:${item.rel}`, async () => saveBlob(await api.blob(`/api/images/download/${item.rel}`), item.name));
    },

    downloadSelected() {
      this.run("download", async () => saveBlob(await api.blob("/api/images/download", { method: "POST", body: { paths: this.selected } }), "images.zip"));
    },

    async remove(body, title, text) {
      if (!await confirmDialog({ title, text, ok: "删除" })) return;
      await this.run("delete", async () => {
        const payload = { ...body };
        if (payload.all_matching && this.selectedTags.length) payload.tags = this.selectedTags;
        await api("/api/images/delete", { method: "POST", body: payload });
        await this.load();
      });
    },

    async removeByDate() {
      await this.run("delete", async () => {
        await api("/api/images/delete", { method: "POST", body: { end_date: this.byDate.date, all_matching: true } });
        this.byDate.open = false;
        await this.load();
      });
    },

    compress() {
      this.run("compress", async () => {
        const result = await api("/api/images/storage/compress", { method: "POST" });
        toast(`已压缩 ${result.compressed} 张图片，节省 ${fmtBytes(result.saved_bytes)}`, "info");
        await this.load();
      });
    },

    openCleanup() {
      this.cleanup.open = true;
      this.previewCleanup();
    },

    previewCleanup() {
      this.run("preview-cleanup", async () => {
        this.cleanup.preview = await api(`/api/images/storage/cleanup-to-target?target_free_mb=${this.cleanup.target}&dry_run=true`, { method: "POST" });
      });
    },

    async cleanupSpace() {
      await this.run("cleanup", async () => {
        const result = await api(`/api/images/storage/cleanup-to-target?target_free_mb=${this.cleanup.target}&dry_run=false`, { method: "POST" });
        this.cleanup.open = false;
        this.cleanup.preview = null;
        toast(`已删除 ${result.removed} 张图片，释放 ${result.freed_mb} MB`, "info");
        await this.load();
      });
    },
  };
});

/* ---------- 页面：logs ---------- */
const LOG_STATUS = {
  running: { label: "调用中", title: "调用中", icon: "loader-circle", tone: "text-info", badge: "badge-info", bar: "progress-info" },
  failed: { label: "失败", title: "调用失败", icon: "circle-x", tone: "text-danger", badge: "badge-error", bar: "progress-error" },
  success: { label: "完成", title: "调用完成", icon: "circle-check", tone: "text-success", badge: "badge-success", bar: "progress-success" },
};

const LOG_FIELDS = {
  category: "日志分类",
  duration_ms: "耗时（毫秒）",
  endpoint: "调用地址",
  key_id: "令牌 ID",
  key_name: "令牌名称",
  model: "模型",
  resolution: "清晰度",
  mode: "生图模式",
  request_text: "请求内容",
  role: "角色",
  stage: "当前阶段",
  started_at: "开始时间",
  status: "状态",
  updated_at: "更新时间",
};

Alpine.data("logs", () => {
  let timer;

  return {
    items: [],
    total: 0,
    page: 1,
    size: 10,
    category: "call",
    statusFilter: "",
    query: "",
    range: [],
    selected: [],
    loading: true,
    error: "",
    auto: true,
    interval: "5",
    detail: null,
    detailTab: "overview",
    refreshedAt: "",
    label: (key) => LOG_FIELDS[key] ?? key,
    status: (log) => LOG_STATUS[log.detail?.status] || LOG_STATUS.success,
    urls: (log) => log.detail?.urls ?? [],
    thumb: (url) => url.replace("/images/", "/image-thumbnails/"),
    duration: (log) => log.detail?.status === "running" ? Date.now() - dayjs(log.detail.started_at).valueOf() : log.detail?.duration_ms,

    init() {
      this.load();
      this.schedule();
      this.$watch("auto", () => this.schedule());
      this.$watch("interval", () => this.schedule());
    },

    destroy() {
      clearInterval(timer);
    },

    schedule() {
      clearInterval(timer);
      if (this.auto) timer = setInterval(() => document.hidden || this.load(), this.interval * 1000);
    },

    async load() {
      const [start_date, end_date] = this.range;
      try {
        const params = Object.entries({
          type: this.category,
          status: this.statusFilter,
          query: this.query.trim(),
          start_date,
          end_date,
          page: this.page,
          page_size: this.size,
        }).filter(([, value]) => value);
        const data = await api(`/api/logs?${new URLSearchParams(params)}`);
        this.items = data.items;
        this.total = data.total;
        if (this.detail) this.detail = data.items.find((log) => log.id === this.detail.id) ?? this.detail;
        this.error = "";
        this.refreshedAt = dayjs().format("HH:mm:ss");
      } catch (error) {
        this.error = error.message;
      } finally {
        this.loading = false;
      }
    },

    go(page, size) {
      Object.assign(this, { page, size, selected: [] });
      this.load();
    },

    get pageSelected() {
      return this.items.length > 0 && this.items.every((log) => this.selected.includes(log.id));
    },

    async remove(ids) {
      if (!await confirmDialog({ title: ids.length > 1 ? "删除所选日志" : "删除日志", text: `删除 ${ids.length} 条日志后无法恢复。`, ok: "删除" })) return;
      try {
        await api("/api/logs/delete", { method: "POST", body: { ids } });
        this.selected = this.selected.filter((id) => !ids.includes(id));
        if (ids.includes(this.detail?.id)) this.detail = null;
        await this.load();
      } catch (error) {
        toast(error.message);
      }
    },

    preview(log, index) {
      lightbox(this.urls(log).map((src) => ({ src, thumb: this.thumb(src) })), index);
    },

    get scalars() {
      return Object.entries(this.detail.detail || {}).filter(([key, value]) => !["urls", "events"].includes(key) && typeof value !== "object");
    },

    get json() {
      return JSON.stringify(this.detail.detail, null, 2);
    },

    format: (value) => typeof value === "object" ? JSON.stringify(value) : String(value),
  };
});

/* ---------- 页面：proxies ---------- */
Alpine.data("proxies", () => ({
  items: [],
  summary: null,
  loading: true,
  query: "",
  statusFilter: "",
  selected: [],
  busy: "",
  statusMeta: {
    ok: ["可用", "badge-success"],
    unknown: ["待检测", "badge-neutral"],
    fail: ["异常", "badge-warning"],
    dead: ["不可用", "badge-error"],
  },
  form: { open: false, id: "", name: "", url: "", entry_url: "", saving: false },
  bulk: { open: false, lines: "", entry_url: "", saving: false },

  init() {
    this.load();
  },

  destroy() {},

  async load() {
    this.loading = true;
    try {
      const res = await api("/api/proxies");
      this.items = res.items || [];
      this.summary = res.summary || null;
      this.selected = [];
    } catch (error) {
      toast(error.message);
    } finally {
      this.loading = false;
    }
  },

  get metrics() {
    const s = this.summary || {};
    return [
      { label: "代理总数", icon: "globe", value: s.total || 0, meta: `已启用 ${s.enabled || 0}` },
      { label: "可用节点", icon: "circle-check", value: s.healthy || 0, meta: "可参与自动分配" },
      { label: "异常节点", icon: "triangle-alert", value: s.abnormal || 0, meta: "探测失败或不可用" },
      { label: "已绑账号", icon: "users-round", value: s.bound || 0, meta: "均衡分配，无硬上限" },
    ];
  },

  get filtered() {
    const q = this.query.trim().toLowerCase();
    return (this.items || []).filter((item) => {
      if (this.statusFilter && item.status !== this.statusFilter) return false;
      if (!q) return true;
      return (item.name || "").toLowerCase().includes(q) || (item.display_url || "").toLowerCase().includes(q);
    });
  },

  get allSelected() {
    return this.filtered.length > 0 && this.selected.length === this.filtered.length;
  },

  get bulkLineCount() {
    return (this.bulk.lines || "").split(/\r?\n/).filter((l) => l.trim() && !l.trim().startsWith("#")).length;
  },

  openForm(item) {
    this.form = {
      open: true,
      id: item?.id || "",
      name: item?.name || "",
      url: item?.url || "",
      entry_url: item?.entry_url || "",
      saving: false,
    };
  },

  async saveForm() {
    this.form.saving = true;
    try {
      if (this.form.id) {
        await api(`/api/proxies/${this.form.id}`, {
          method: "POST",
          body: { name: this.form.name, url: this.form.url, entry_url: this.form.entry_url },
        });
      } else {
        const res = await api("/api/proxies", {
          method: "POST",
          body: { items: [{ name: this.form.name, url: this.form.url, entry_url: this.form.entry_url }] },
        });
        if (res.errors?.length) throw new Error(res.errors[0].error);
        if (!res.added && res.skipped) toast("该代理地址已存在，已跳过", "info");
      }
      this.form.open = false;
      await this.load();
    } catch (error) {
      toast(error.message);
    } finally {
      this.form.saving = false;
    }
  },

  openBulk() {
    this.bulk = { open: true, lines: "", entry_url: "", saving: false };
  },

  async readBulkTxt(event) {
    const file = event.target.files[0];
    event.target.value = "";
    if (!file) return;
    this.bulk.lines = [this.bulk.lines, await file.text()].filter(Boolean).join("\n");
  },

  async saveBulk() {
    this.bulk.saving = true;
    try {
      const res = await api("/api/proxies", {
        method: "POST",
        body: { lines: this.bulk.lines, entry_url: this.bulk.entry_url },
      });
      this.bulk.open = false;
      toast(`新增 ${res.added} 个，跳过 ${res.skipped} 个${res.errors?.length ? `，失败 ${res.errors.length} 个：${res.errors[0].error}` : ""}`, res.errors?.length ? "error" : "info");
      await this.load();
    } catch (error) {
      toast(error.message);
    } finally {
      this.bulk.saving = false;
    }
  },

  async toggleEnabled(item, enabled) {
    try {
      await api(`/api/proxies/${item.id}`, { method: "POST", body: { enabled } });
      await this.load();
    } catch (error) {
      toast(error.message);
      await this.load();
    }
  },

  async testOne(item) {
    this.busy = "test:" + item.id;
    try {
      const res = await api(`/api/proxies/${item.id}/test`, { method: "POST", body: {} });
      const st = res.item;
      st.status === "ok"
        ? toast(`节点可用，耗时 ${st.latency_ms} ms`, "info")
        : toast(`节点探测失败：${st.last_error || st.status}`);
      await this.load();
    } catch (error) {
      toast(error.message);
    } finally {
      this.busy = "";
    }
  },

  async testAll() {
    this.busy = "test-all";
    try {
      await api("/api/proxies/test-all", { method: "POST", body: {} });
      await this.load();
      toast("全部启用节点测速完成", "info");
    } catch (error) {
      toast(error.message);
    } finally {
      this.busy = "";
    }
  },

  async rebind(item) {
    if (!await confirmDialog({ title: "迁移已绑账号", text: `将该节点上绑定的 ${item.bound_count} 个账号自动重新分配到其他健康代理节点。`, ok: "确认迁移", danger: false })) return;
    this.busy = "rebind:" + item.id;
    try {
      const res = await api(`/api/proxies/${item.id}/rebind`, { method: "POST", body: {} });
      toast(`已迁移 ${res.moved} 个账号到 ${res.target_name}`, "info");
      await this.load();
    } catch (error) {
      toast(error.message);
    } finally {
      this.busy = "";
    }
  },

  get selectedBoundCount() {
    const picked = new Set(this.selected);
    return (this.items || []).reduce((sum, item) => sum + (picked.has(item.id) ? (item.bound_count || 0) : 0), 0);
  },

  async unbindAccounts(proxyIds, title) {
    if (!proxyIds?.length) return;
    if (!await confirmDialog({
      title,
      text: "仅解除账号与代理节点的绑定关系，不会删除代理节点或账号。",
      ok: "确认解绑",
      danger: false,
    })) return;
    this.busy = "unbind";
    try {
      const res = await api("/api/accounts/unbind-proxy", { method: "POST", body: { proxy_ids: proxyIds } });
      toast(`已解绑 ${res.unbound} 个账号`, "info");
      await this.load();
    } catch (error) {
      toast(error.message);
    } finally {
      this.busy = "";
    }
  },

  async remove(ids, title) {
    if (!await confirmDialog({ title, text: "删除后已绑定该节点的账号将解除绑定，无法恢复。", ok: "删除" })) return;
    this.busy = "delete";
    try {
      await api("/api/proxies", { method: "DELETE", body: { ids } });
      await this.load();
    } catch (error) {
      toast(error.message);
    } finally {
      this.busy = "";
    }
  },
}));

/* ---------- 页面：settings ---------- */
const SETTING_TABS = [
  { key: "global", label: "全局设置", fields: ["image_model_name", "default_upstream_model_name", "default_thinking_effort", "image_codex_model", "image_codex_image_model", "global_system_prompt"] },
  { key: "models", label: "模型配置", fields: ["model_catalog"] },
  { key: "account", label: "账号维护", fields: ["refresh_account_interval_minute", "auto_remove_invalid_accounts", "auto_remove_rate_limited_accounts"] },
  { key: "auth_service", label: "认证服务", fields: ["auth_service", "proxy_pool"] },
  { key: "image", label: "图片生成", fields: ["base_url", "image_retention_days", "cleanup_protect_gallery", "cleanup_protect_user_images", "image_poll_timeout_secs", "image_account_concurrency", "image_account_retries", "image_max_concurrency", "image_preflight_quota_check", "remove_conversation_after_result"] },
  { key: "upscale", label: "图片超分", fields: ["image_upscale"] },
  { key: "storage", label: "图片存储", fields: ["image_storage"] },
  { key: "security", label: "内容安全", fields: ["security"] },
  { key: "backup", label: "R2 灾备", fields: ["backup"] },
  { key: "proxy", label: "网络代理", fields: ["proxy"] },
  { key: "clearance", label: "FlareSolverr", fields: ["proxy_runtime"] },
];

const RECOMMENDED_IMAGE_MODELS = [
  "gpt-image-2.6-sunburst",
  "gpt-image-2.6-flare",
  "gpt-image-2.5-sunburst",
  "gpt-image-2.5-flare",
  "gpt-image-2",
];

Alpine.data("settings", () => ({
  tabs: SETTING_TABS,
  tab: "global",
  config: null,
  saved: null,
  busy: "",
  targetUrl: "https://chatgpt.com",
  sensitiveText: "",
  modelCatalog: null,
  customModelId: "",
  customModelName: "",
  backups: [],
  backupState: null,
  backupDetail: null,
  results: {},
  onOff: [[true, "开启"], [false, "关闭"]],
  authModes: [["codex", "Codex OAuth"], ["session", "ChatGPT Web"]],
  workspacePolicies: [["auto", "自动"], ["prefer_organization", "组织优先"], ["prefer_personal", "个人优先"]],
  thinking: [["auto", "自动"], ["standard", "标准"], ["extended", "扩展"], ["max", "最大"]],
  storageModes: [["local", "仅本机"], ["webdav", "仅 WebDAV"], ["both", "本机和 WebDAV"]],
  upscaleEngines: [["auto", "自动优选"], ["http", "HTTP AI"], ["cli", "本地 CLI"], ["builtin", "内置算法"]],
  egressModes: [["direct", "直连"], ["single_proxy", "单代理 / WARP"]],
  clearanceModes: [["none", "不启用"], ["manual", "手动 Cookie"], ["flaresolverr", "FlareSolverr"]],
  imageNumbers: [
    { key: "image_retention_days", label: "图片保留时间", desc: "超过该天数的生成图片会被自动清理。", unit: "天" },
    { key: "image_poll_timeout_secs", label: "图片轮询超时", desc: "等待单次图片生成结果的最长时间。", unit: "秒" },
    { key: "image_account_concurrency", label: "单账号图片并发", desc: "同一账号同时进行的图片任务数量上限。", unit: "个" },
    { key: "image_account_retries", label: "失败换号重试", desc: "生图失败（内容违规除外）时更换账号重试的次数，0 为不重试。", unit: "次" },
    { key: "image_max_concurrency", label: "全局生图并发上限", desc: "单实例同时处理的生图上限，超出返回 429 保护延迟；0 为不限制。", unit: "路" },
  ],
  clearanceNumbers: [
    { key: "timeout_sec", label: "获取超时", desc: "单次获取通行凭证允许等待的最长时间。" },
    { key: "refresh_interval", label: "刷新间隔", desc: "通行凭证自动重新获取的间隔。" },
  ],

  init() {
    this.load();
    this.$watch("tab", (next) => {
      if (next === "backup" && !this.backups.length) this.loadBackups();
      if (next === "models" && !this.modelCatalog) this.loadModelCatalog();
    });
  },

  async load() {
    try {
      const { config } = await api("/api/settings");
      config.model_catalog = {
        remote_url: "https://raw.githubusercontent.com/Wei-Shaw/model-price-repo/main/model_prices_and_context_window.json",
        hash_url: "https://raw.githubusercontent.com/Wei-Shaw/model-price-repo/main/model_prices_and_context_window.sha256",
        sync_interval_minutes: 60,
        include_dated: false,
        strict_allowlist: true,
        configured: false,
        enabled_models: [],
        custom_models: [],
        ...(config.model_catalog || {}),
      };
      if (!Array.isArray(config.model_catalog.custom_models)) {
        config.model_catalog.custom_models = [];
      }
      if (!config.model_catalog.configured && !(config.model_catalog.enabled_models || []).length) {
        config.model_catalog.enabled_models = [...RECOMMENDED_IMAGE_MODELS];
      }
      config.image_upscale = { engine: "auto", fallback_builtin: true, timeout_secs: 120, cli_model: "realesrgan-x4plus", builtin_sharpen: 0.65, max_concurrency: 0, ...(config.image_upscale || {}) };
      config.security = { sensitive_words: [], ai_review: { enabled: false, base_url: "", model: "", prompt: "" }, ...(config.security || {}) };
      config.security.ai_review = { enabled: false, base_url: "", model: "", prompt: "", ...(config.security.ai_review || {}) };
      config.backup = { enabled: false, provider: "cloudflare_r2", prefix: "backups", interval_minutes: 360, rotation_keep: 10, encrypt: false, include: { config: true, accounts: true, api_keys: true, conversations: true, gallery: true, cdks: true, logs: false, images: false }, ...(config.backup || {}) };
      config.backup.include = { config: true, accounts: true, api_keys: true, conversations: true, gallery: true, cdks: true, logs: false, images: false, ...(config.backup.include || {}) };
      config.proxy_pool = { probe_interval_min: 10, probe_timeout_sec: 10, max_failures: 2, default_entry_proxy: "", ...(config.proxy_pool || {}) };
      config.auth_service = { base_url: "", service_token: "", has_service_token: false, default_mode: "codex", workspace_policy: "auto", allow_direct: false, timeout_secs: 300, max_concurrency: 4, auto_relogin: { enabled: true, cooldown_minutes: 30, max_failures: 3, expiring_hours: 24 }, ...(config.auth_service || {}) };
      config.auth_service.auto_relogin = { enabled: true, cooldown_minutes: 30, max_failures: 3, expiring_hours: 24, ...(config.auth_service.auto_relogin || {}) };
      this.sensitiveText = (config.security.sensitive_words || []).join("\n");
      this.saved = JSON.parse(JSON.stringify(config));
      this.results = {};
      this.config = config;
    } catch (error) {
      toast(error.message);
    }
  },

  syncSensitiveWords() {
    if (!this.config?.security) return;
    this.config.security.sensitive_words = this.sensitiveText.split(/\r?\n/).map((s) => s.trim()).filter(Boolean);
  },

  async run(name, task) {
    this.busy = name;
    try {
      await task();
    } catch (error) {
      toast(error.message);
    } finally {
      this.busy = "";
    }
  },

  isDirty(tab) {
    if (!this.config || !this.saved) return false;
    const group = SETTING_TABS.find((item) => item.key === tab);
    if (!group) return false;
    return group.fields.some((key) => JSON.stringify(this.config[key]) !== JSON.stringify(this.saved[key]));
  },

  get dirty() {
    if (!this.config || !this.saved) return false;
    return SETTING_TABS.some((item) => this.isDirty(item.key));
  },

  undo() {
    if (!this.saved) return;
    this.config = JSON.parse(JSON.stringify(this.saved));
    this.sensitiveText = (this.config.security?.sensitive_words || []).join("\n");
    this.customModelId = "";
    this.customModelName = "";
    this.results = {};
  },

  async save() {
    if (!this.config || !this.saved) return;
    const fields = SETTING_TABS.filter((item) => this.isDirty(item.key)).flatMap((item) => item.fields);
    if (!fields.length) return;
    const { config } = await api("/api/settings", { method: "POST", body: Object.fromEntries(fields.map((key) => [key, this.config[key]])) });
    fields.forEach((key) => {
      if (config[key] !== undefined) {
        if (key === "model_catalog" && config[key]) {
          config[key] = {
            enabled_models: [],
            custom_models: [],
            ...config[key],
          };
          if (!Array.isArray(config[key].enabled_models)) config[key].enabled_models = [];
          if (!Array.isArray(config[key].custom_models)) config[key].custom_models = [];
        }
        this.config[key] = config[key];
        this.saved[key] = JSON.parse(JSON.stringify(config[key]));
      }
    });
    if (fields.includes("model_catalog")) {
      await this.loadModelCatalog();
    }
  },

  async loadModelCatalog() {
    try {
      const catalog = await api("/api/models/catalog");
      this.modelCatalog = catalog;
    } catch (error) {
      toast(error.message);
    }
  },

  syncModels() {
    this.run("sync-models", async () => {
      if (this.isDirty("models")) await this.save();
      const catalog = await api("/api/models/catalog/sync", { method: "POST", body: {} });
      this.modelCatalog = catalog;
      if (catalog.last_error) {
        toast(`同步失败：${catalog.last_error}`);
      } else {
        toast(`已同步 ${(catalog.models || []).length} 个图片模型`, "success");
      }
    });
  },

  get catalogModels() {
    const customList = Array.isArray(this.config?.model_catalog?.custom_models) ? this.config.model_catalog.custom_models : [];
    const enabledList = Array.isArray(this.config?.model_catalog?.enabled_models) ? this.config.model_catalog.enabled_models : [];
    const customById = new Map();
    for (const item of customList) {
      const id = String(item?.id || "").trim().toLowerCase();
      if (id) customById.set(id, { id, display_name: String(item?.display_name || "").trim() });
    }
    const items = [];
    const seen = new Set();
    for (const m of (this.modelCatalog?.models || [])) {
      const id = String(m?.id || "").trim().toLowerCase();
      if (!id || seen.has(id) || m.source === "custom") continue;
      seen.add(id);
      const override = customById.get(id);
      items.push({
        ...m,
        id,
        display_name: (override && override.display_name) || m.display_name || id,
      });
    }
    for (const cm of customById.values()) {
      if (seen.has(cm.id)) continue;
      seen.add(cm.id);
      items.push({
        id: cm.id,
        display_name: cm.display_name || cm.id,
        source: "custom",
      });
    }
    for (const rawId of enabledList) {
      const id = String(rawId || "").trim().toLowerCase();
      if (!id || seen.has(id)) continue;
      seen.add(id);
      items.push({
        id,
        display_name: id,
        source: "custom",
      });
    }
    return items;
  },

  addCustomModel() {
    if (!this.config?.model_catalog) return;
    const id = String(this.customModelId || "").trim().toLowerCase();
    const displayName = String(this.customModelName || "").trim();
    if (!id) {
      toast("请输入模型 ID", "warning");
      return;
    }
    if (/\s/.test(id)) {
      toast("模型 ID 不能包含空格", "warning");
      return;
    }
    const list = [...(this.config.model_catalog.custom_models || [])];
    const idx = list.findIndex((item) => String(item?.id || "").trim().toLowerCase() === id);
    if (idx >= 0) {
      list[idx] = { id, display_name: displayName || list[idx].display_name || "" };
    } else {
      list.push({ id, display_name: displayName });
    }
    this.config.model_catalog.custom_models = list;
    this.toggleEnabledModel(id, true);
    this.customModelId = "";
    this.customModelName = "";
  },

  removeCustomModel(id) {
    if (!this.config?.model_catalog) return;
    const target = String(id || "").trim().toLowerCase();
    if (!target) return;
    this.config.model_catalog.custom_models = (this.config.model_catalog.custom_models || []).filter(
      (item) => String(item?.id || "").trim().toLowerCase() !== target,
    );
    this.config.model_catalog.enabled_models = (this.config.model_catalog.enabled_models || []).filter(
      (item) => String(item || "").trim().toLowerCase() !== target,
    );
  },

  isModelEnabled(id) {
    return (this.config?.model_catalog?.enabled_models || []).includes(id);
  },

  toggleEnabledModel(id, checked) {
    if (!this.config?.model_catalog) return;
    const current = [...(this.config.model_catalog.enabled_models || [])];
    const next = checked ? [...new Set([...current, id])] : current.filter((item) => item !== id);
    this.config.model_catalog.enabled_models = next;
  },

  selectAllModels() {
    if (!this.config?.model_catalog) return;
    this.config.model_catalog.enabled_models = this.catalogModels.map((m) => m.id);
  },

  selectRecommendedModels() {
    if (!this.config?.model_catalog) return;
    const known = new Set(this.catalogModels.map((m) => m.id));
    this.config.model_catalog.enabled_models = RECOMMENDED_IMAGE_MODELS.filter((id) => !known.size || known.has(id));
  },

  clearSelectedModels() {
    if (!this.config?.model_catalog) return;
    this.config.model_catalog.enabled_models = [];
  },

  testUpscale() {
    this.run("test-upscale", async () => {
      await this.save();
      const { result } = await api("/api/upscale/test", { method: "POST", body: {} });
      this.results.upscale = {
        ok: result.ok,
        text: result.ok ? `超分可用：引擎 ${result.engine}，${result.input_size} → ${result.output_size}（${result.latency_ms} ms）` : `测试失败：${result.error}`,
      };
    });
  },

  testAuthService() {
    this.run("test-auth-service", async () => {
      await this.save();
      const { result } = await api("/api/auth-service/test", { method: "POST", body: {} });
      this.results.auth_service = {
        ok: result.ok,
        text: result.ok ? `服务就绪（healthz/readyz 正常，耗时 ${result.latency_ms} ms）` : `检测失败：${result.error}`,
      };
    });
  },

  testBackup() {
    this.run("test-backup", async () => {
      await this.save();
      const { result } = await api("/api/backup/test", { method: "POST", body: {} });
      this.results.backup = { ok: result.ok, text: result.ok ? `R2 连接正常（${result.latency_ms} ms）` : `连接失败：${result.error}` };
    });
  },

  loadBackups() {
    this.run("list-backups", async () => {
      const res = await api("/api/backups");
      this.backups = res.items || [];
      this.backupState = res.state || null;
      if (res.error) this.results.backup = { ok: false, text: res.error };
    });
  },

  runBackup() {
    this.run("run-backup", async () => {
      await this.save();
      const res = await api("/api/backups/run", { method: "POST", body: {} });
      this.backupState = res.state;
      this.results.backup = { ok: true, text: `备份完成：${res.state.last_object}` };
      await this.loadBackups();
    });
  },

  inspectBackup(key) {
    this.run("inspect", async () => {
      this.backupDetail = await api(`/api/backups/detail?key=${encodeURIComponent(key)}`);
    });
  },

  downloadBackup(key) {
    this.run("download-backup", async () => {
      const blob = await api.blob(`/api/backups/download?key=${encodeURIComponent(key)}`);
      saveBlob(blob, key.split("/").pop().replace(/\.enc$/, ""));
    });
  },

  async deleteBackup(key) {
    if (!await confirmDialog({ title: "删除远程备份", text: `确定从 R2 删除「${key}」吗？`, ok: "删除" })) return;
    await this.run("delete-backup", async () => {
      await api("/api/backups/delete", { method: "POST", body: { key } });
      await this.loadBackups();
    });
  },

  testProxy() {
    this.run("test-proxy", async () => {
      const { result } = await api("/api/proxy/test", { method: "POST", body: { url: this.config.proxy } });
      this.results.proxy = { ok: result.ok, text: result.ok ? `连接正常：HTTP ${result.status}，${result.latency_ms} ms` : `连接失败：${result.error}` };
    });
  },

  testStorage() {
    this.run("test-storage", async () => {
      await this.save();
      const { result } = await api("/api/image-storage/test", { method: "POST", body: {} });
      this.results.storage = { ok: result.ok, text: result.ok ? `连接可用：HTTP ${result.status}` : `连接失败：${result.error ?? `HTTP ${result.status}`}` };
    });
  },

  syncStorage() {
    this.run("sync", async () => {
      await this.save();
      const { result } = await api("/api/image-storage/sync", { method: "POST", body: {} });
      this.results.storage = { ok: !result.failed, text: `同步完成：上传 ${result.uploaded}，跳过 ${result.skipped}，失败 ${result.failed}` };
    });
  },

  testRuntimeProxy() {
    this.run("test-runtime", async () => {
      await this.save();
      const { result } = await api("/api/proxy/test", { method: "POST", body: { url: "" } });
      this.results.runtime = { ok: result.ok, text: result.ok ? `代理可用：HTTP ${result.status}，${result.latency_ms} ms，来源 ${result.proxy_source}` : `代理不可用：${result.error}（${result.latency_ms} ms）` };
    });
  },

  testClearance() {
    this.run("test-clearance", async () => {
      await this.save();
      const { result } = await api("/api/proxy/clearance/test", { method: "POST", body: { target_url: this.targetUrl } });
      this.results.clearance = { ok: result.ok, text: result.ok ? `获取成功：${result.has_cookies ? "已取得 Cookie" : "未取得 Cookie"}，${result.latency_ms} ms` : `获取失败：${result.error ?? result.status}（${result.latency_ms} ms）` };
    });
  },
}));

/* ---------- 页面：docs ---------- */
const docs = [
  {
    title: "模型列表", method: "GET", path: "/v1/models",
    input: [["Authorization", "header", "Bearer <auth-key>。"]],
    output: [["data", "array", "模型列表，包含 id、object、created、owned_by，生图模型额外带 type 为 image。"]],
    example: (base, key) => `curl ${base}/v1/models \\
  -H "Authorization: Bearer ${key}"`,
  },
  {
    title: "聊天补全", method: "POST", path: "/v1/chat/completions",
    input: [["model", "string", "模型名，例如 gpt-6-mini，也可用于图片兼容场景。"], ["messages", "array", "OpenAI 兼容消息数组。"], ["stream", "boolean", "可选，是否流式返回。"], ["n", "number", "可选，图片兼容场景会解析为生成数量。"]],
    output: [["id", "string", "响应 ID。"], ["choices", "array", "OpenAI 兼容 choices。"], ["usage", "object", "可选，token 使用信息。"]],
    example: (base, key) => `curl ${base}/v1/chat/completions \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${key}" \\
  -d '{"model":"gpt-6-mini","messages":[{"role":"user","content":"你好"}]}'`,
  },
  {
    title: "Responses", method: "POST", path: "/v1/responses",
    input: [["model", "string", "模型名。"], ["input", "string | array | object", "用户输入，图片生成会从中解析提示词。"], ["tools", "array", "可选，传入 web_search 可开启联网搜索。"], ["stream", "boolean", "可选，是否流式返回。"]],
    output: [["id", "string", "响应 ID。"], ["output", "array", "Responses 兼容输出。"], ["status", "string", "响应状态。"]],
    example: (base, key) => `curl ${base}/v1/responses \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${key}" \\
  -d '{"model":"gpt-6-mini","input":"搜索 ChatGPT 最新动态","tools":[{"type":"web_search"}]}'`,
  },
  {
    title: "图片生成", method: "POST", path: "/v1/images/generations",
    input: [["prompt", "string", "图片生成提示词。"], ["model", "string", "可选，默认为生图模型。"], ["n", "number", "可选，生成数量，当前限制 1-4。"], ["size", "string", "可选，图片尺寸。"], ["quality", "string", "可选，默认 auto。"], ["response_format", "string", "可选，默认 b64_json。"]],
    output: [["data", "array", "图片结果列表。"], ["data[].b64_json", "string", "base64 图片内容。"], ["data[].url", "string", "部分配置下返回图片 URL。"]],
    example: (base, key) => `curl ${base}/v1/images/generations \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${key}" \\
  -d '{"model":"gpt-image-2.6","prompt":"一张极简产品海报","n":1}'`,
  },
  {
    title: "图片编辑", method: "POST", path: "/v1/images/edits",
    input: [["image", "file | file[] | URL", "参考图，支持 multipart 上传，也支持 JSON 图片链接。"], ["prompt", "string", "编辑提示词。"], ["model", "string", "可选，默认为生图模型。"], ["n", "number", "可选，生成数量，当前限制 1-4。"], ["size", "string", "可选，图片尺寸。"], ["quality", "string", "可选，默认 auto。"]],
    output: [["data", "array", "编辑后的图片结果列表。"], ["data[].b64_json", "string", "base64 图片内容。"], ["data[].url", "string", "部分配置下返回图片 URL。"]],
    example: (base, key) => `curl ${base}/v1/images/edits \\
  -H "Authorization: Bearer ${key}" \\
  -F "model=gpt-image-2.6" \\
  -F "prompt=改成赛博朋克夜景" \\
  -F "image=@./input.png"`,
  },
  {
    title: "语音合成", method: "POST", path: "/v1/audio/speech",
    input: [["input", "string", "要合成的文本，必填。"], ["voice", "string", "可选，官网音色 juniper/maple/cove/breeze/orbit/glimmer/ember/fathom/vale，也兼容 alloy/ash/coral 等 OpenAI 音色名。"], ["response_format", "string", "可选，音频格式，默认 mp3。"], ["model", "string", "可选，仅回显用途。"]],
    output: [["binary", "audio", "音频二进制内容，Content-Type 形如 audio/mpeg。"], ["error", "object", "失败时返回 { detail: { error } }。"]],
    example: (base, key) => `curl ${base}/v1/audio/speech \\
  -H "Authorization: Bearer ${key}" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"gpt-tts","input":"你好，这是一段语音合成的测试。","voice":"alloy"}' \\
  --output speech.mp3`,
  },
  {
    title: "语音转写", method: "POST", path: "/v1/audio/transcriptions",
    input: [["file", "file", "音频文件，必填，multipart 上传。"], ["response_format", "string", "可选，传 text 时返回纯文本。"], ["model", "string", "可选，仅回显用途。"]],
    output: [["text", "string", "转写出的文本内容。"]],
    example: (base, key) => `curl ${base}/v1/audio/transcriptions \\
  -H "Authorization: Bearer ${key}" \\
  -F "file=@speech.mp3" \\
  -F "model=gpt-transcribe"`,
  },
  {
    title: "已有图片超分", method: "POST", path: "/api/images/upscale",
    input: [["path", "string", "图片相对路径（例如 2026/12/04/xxx.png）。"], ["target", "string", "目标清晰度：2k 或 4k。"]],
    output: [["item.url", "string", "超分后的新图片地址。"], ["item.engine", "string", "实际使用的超分引擎（http / cli / builtin）。"], ["item.width / height", "number", "输出图片像素尺寸。"]],
    example: (base, key) => `curl ${base}/api/images/upscale \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${key}" \\
  -d '{"path":"2026/12/04/example.png","target":"4k"}'`,
  },
  {
    title: "任务状态查询", method: "GET", path: "/api/tasks?type={type}&ids={taskId1,taskId2}",
    input: [["type", "string", "可选，逗号分隔任务类型：image_generation、image_edit。"], ["ids", "string", "可选，逗号分隔数据库任务 ID；不传则返回当前用户任务。"]],
    output: [["items", "array", "任务列表，每个任务的 results 是关系化产物列表。"], ["missing_ids", "string[]", "查询指定 ids 时，返回未找到的任务 ID。"], ["items[].results[].url", "string", "图片或文件下载地址。"]],
    example: (base, key) => `curl "${base}/api/tasks?type=image_generation&ids=<task_id>" \\
  -H "Authorization: Bearer ${key}"`,
  },
  {
    title: "取消图片任务", method: "POST", path: "/api/tasks/cancel",
    input: [["ids", "number[]", "要取消的排队中/运行中任务 ID 列表（自动退还预扣额度）。"]],
    output: [["canceled", "number", "实际取消的任务数量。"]],
    example: (base, key) => `curl ${base}/api/tasks/cancel \\
  -H "Content-Type: application/json" \\
  -H "Authorization: Bearer ${key}" \\
  -d '{"ids":[123]}'`,
  },
];

Alpine.data("docs", () => {
  let observer;
  return {
    docs,
    base: location.origin,
    key: session.get().key,
    models: [],
    guides: [["overview", "接入说明"], ["authentication", "身份认证"], ["models", "可用模型"]],
    active: "overview",

    init() {
      api("/v1/models").then((result) => this.models = result.data.map((model) => model.id)).catch((error) => toast(error.message));
      this.$nextTick(() => {
        observer = new IntersectionObserver((entries) => {
          const hit = entries.find((e) => e.isIntersecting);
          if (hit?.target?.id) this.active = hit.target.id;
        }, { rootMargin: "-15% 0px -70% 0px" });
        document.querySelectorAll(".docs-section[id]").forEach((el) => observer.observe(el));
      });
    },

    destroy() {
      observer?.disconnect();
    },

    jump(id) {
      this.active = id;
      document.getElementById(id)?.scrollIntoView({ behavior: "smooth" });
    },
  };
});

/* ---------- 页面：publicGallery（公共社区画廊） ---------- */
Alpine.data("publicGallery", () => {
  let onResize;
  return {
    items: [],
    cursor: "",
    hasMore: false,
    includeHidden: false,
    loading: true,
    focused: null,
    colCount: masonryColCount(),

    init() {
      this.reload();
      onResize = () => this.colCount = masonryColCount();
      addEventListener("resize", onResize);
    },

    destroy() {
      removeEventListener("resize", onResize);
    },

    get columns() {
      return distributeMasonry(this.items, this.colCount);
    },

    async reload() {
      this.items = [];
      this.cursor = "";
      this.hasMore = false;
      await this.loadMore();
    },

    async loadMore() {
      this.loading = true;
      try {
        const params = new URLSearchParams({ limit: "24", ...(this.cursor && { cursor: this.cursor }), ...(this.includeHidden && { include_hidden: "true" }) });
        const res = await api(`/api/gallery/feed?${params}`);
        this.items.push(...(res.items || []));
        this.cursor = res.next_cursor || "";
        this.hasMore = Boolean(res.has_more);
      } catch (error) {
        toast(error.message);
      } finally {
        this.loading = false;
      }
    },

    openDetail(item) {
      this.focused = item;
    },

    redraw(item) {
      this.focused = null;
      handoffRedraw(item);
    },

    async toggleHide(item) {
      try {
        const action = item.status === "hidden" ? "unhide" : "hide";
        await api(`/api/gallery/items/${item.id}/${action}`, { method: "POST" });
        item.status = action === "hide" ? "hidden" : "visible";
        if (!this.includeHidden && item.status === "hidden") {
          this.items = this.items.filter((i) => i.id !== item.id);
          this.focused = null;
        }
      } catch (error) {
        toast(error.message);
      }
    },

    async removeItem(item) {
      if (!await confirmDialog({ title: "删除画廊作品", text: "确定从公共画廊移除该作品吗？（原图文件不会被删除）", ok: "确定" })) return;
      try {
        await api(`/api/gallery/items/${item.id}`, { method: "DELETE" });
        this.items = this.items.filter((i) => i.id !== item.id);
        this.focused = null;
      } catch (error) {
        toast(error.message);
      }
    },
  };
});

/* ---------- 页面：works（我的作品） ---------- */
Alpine.data("works", () => {
  let onResize;
  return {
    items: [],
    publishedMap: {},
    loading: true,
    busy: false,
    focused: null,
    colCount: masonryColCount(),

    init() {
      this.load();
      onResize = () => this.colCount = masonryColCount();
      addEventListener("resize", onResize);
    },

    destroy() {
      removeEventListener("resize", onResize);
    },

    get columns() {
      return distributeMasonry(this.items, this.colCount);
    },

    async load() {
      this.loading = true;
      try {
        const res = await api("/api/me/images");
        this.items = res.items || [];
        if (this.items.length) {
          const batch = await api("/api/gallery/published/batch", { method: "POST", body: { image_rels: this.items.map((i) => i.rel) } }).catch(() => ({ items: {} }));
          this.publishedMap = batch.items || {};
        } else {
          this.publishedMap = {};
        }
      } catch (error) {
        toast(error.message);
      } finally {
        this.loading = false;
      }
    },

    redraw(item) {
      this.focused = null;
      handoffRedraw(item);
    },

    async upscale(item, target) {
      this.busy = true;
      try {
        const res = await api("/api/images/upscale", { method: "POST", body: { path: item.rel, target } });
        toast(`超分 ${target.toUpperCase()} 完成（${res.item.width}×${res.item.height} · ${res.item.engine}）`, "success");
        await this.load();
      } catch (error) {
        toast(error.message);
      } finally {
        this.busy = false;
      }
    },

    async publishWork(item) {
      this.busy = true;
      try {
        await api("/api/gallery/publish", { method: "POST", body: { image_rel: item.rel, prompt: item.prompt || "" } });
        this.publishedMap[item.rel] = { status: "visible" };
        toast("已发布到公共画廊", "success");
      } catch (error) {
        toast(error.message);
      } finally {
        this.busy = false;
      }
    },

    async deleteWork(item) {
      if (!await confirmDialog({ title: "删除作品", text: "删除后原图与关联的画廊记录都将被移除，无法恢复。", ok: "删除" })) return;
      try {
        await api("/api/me/images/delete", { method: "POST", body: { paths: [item.rel] } });
        this.items = this.items.filter((i) => i.rel !== item.rel);
        this.focused = null;
      } catch (error) {
        toast(error.message);
      }
    },
  };
});

/* ---------- 页面：cdk（CDK 批量发卡管理） ---------- */
function defaultCDKQuotas() {
  return Object.fromEntries(QUOTA_FIELDS.map(({ key }) => [key, { quota: 100, unlimited: true }]));
}

Alpine.data("cdk", () => ({
  quotaFields: QUOTA_FIELDS,
  stats: { total: 0, active: 0, used: 0, expired: 0 },
  items: [],
  total: 0,
  page: 1,
  size: 20,
  query: "",
  statusFilter: "all",
  loading: true,
  busy: false,
  generated: [],
  create: { open: false, usage_type: "single", count: 10, max_uses: 50, custom_code: "", expires_at: "", account_tier: "free", plan: ["free"], route: ["web"], quotas: defaultCDKQuotas() },

  init() {
    this.load();
  },

  async load() {
    this.loading = true;
    try {
      const [stats, list] = await Promise.all([
        api("/api/cdk/stats"),
        api("/api/cdk/list", { method: "POST", body: { status: this.statusFilter, query: this.query.trim(), limit: this.size, offset: (this.page - 1) * this.size } }),
      ]);
      this.stats = stats;
      this.items = list.items || [];
      this.total = list.total || 0;
    } catch (error) {
      toast(error.message);
    } finally {
      this.loading = false;
    }
  },

  openCreate() {
    this.create = { open: true, usage_type: "single", count: 10, max_uses: 50, custom_code: "", expires_at: "", account_tier: "free", plan: ["free"], route: ["web"], quotas: defaultCDKQuotas() };
  },

  async submitCreate() {
    this.busy = true;
    try {
      const quota_config = {};
      for (const { key } of QUOTA_FIELDS) {
        quota_config[`${key}_unlimited`] = Boolean(this.create.quotas[key].unlimited);
        quota_config[`${key}_quota`] = Math.max(0, Number(this.create.quotas[key].quota) || 0);
      }
      const res = await api("/api/cdk/batch-create", {
        method: "POST",
        body: {
          count: this.create.count,
          usage_type: this.create.usage_type,
          max_uses: this.create.max_uses,
          custom_code: this.create.custom_code,
          expires_at: this.create.expires_at,
          account_tier: this.create.account_tier,
          plan: this.create.plan,
          route: this.create.route,
          quota_config,
        },
      });
      this.create.open = false;
      this.generated = res.items || [];
      await this.load();
    } catch (error) {
      toast(error.message);
    } finally {
      this.busy = false;
    }
  },

  exportCSV() {
    const header = "\uFEFF兑换码,类型,最大次数,用户等级,过期时间\n";
    const rows = this.generated.map((i) => `${i.code},${i.usage_type === "multiple" ? "营销码" : "单次码"},${i.max_uses},${i.account_tier},${i.expires_at || "永不过期"}`).join("\n");
    saveBlob(new Blob([header + rows], { type: "text/csv;charset=utf-8" }), `cdks-${dayjs().format("YYYYMMDD-HHmmss")}.csv`);
  },

  async remove(item) {
    const used = item.current_uses > 0;
    const text = used ? `该 CDK 已被核销 ${item.current_uses} 次，强制删除不会影响已创建的用户密钥。确定强制删除吗？` : `确定删除兑换码「${item.code}」吗？`;
    if (!await confirmDialog({ title: used ? "强制删除已使用 CDK" : "删除 CDK", text, ok: used ? "强制删除" : "删除" })) return;
    try {
      await api(`/api/cdk/${item.id}?force=${used}`, { method: "DELETE" });
      await this.load();
    } catch (error) {
      toast(error.message);
    }
  },
}));

/* ---------- 页面：register（自动注册与异常修复） ---------- */
Alpine.data("register", () => {
  let source;
  return {
    state: { running: false, repairing: false, logs: [] },
    cfg: { mode: "total", total: 10, threads: 2, proxy: "", target_quota: 50, target_available: 10, check_interval: 30, fixed_password: "", mail: { request_timeout: 30, wait_timeout: 60, wait_interval: 3, providers: [] } },
    saving: false,
    cfgLoaded: false,

    init() {
      this.connect();
    },

    destroy() {
      source?.close();
    },

    connect() {
      const token = session.get()?.key || "";
      source = new EventSource(`/api/register/events?token=${encodeURIComponent(token)}`);
      source.onmessage = (event) => {
        try {
          const data = JSON.parse(event.data);
          this.state = data;
          if (!this.cfgLoaded && data.config) {
            this.cfg = JSON.parse(JSON.stringify(data.config));
            this.cfg.mail ||= { request_timeout: 30, wait_timeout: 60, wait_interval: 3, providers: [] };
            this.cfg.mail.providers ||= [];
            this.cfgLoaded = true;
          }
          this.$nextTick(() => {
            if (this.$refs.console) this.$refs.console.scrollTop = this.$refs.console.scrollHeight;
          });
        } catch {}
      };
    },

    addProvider() {
      this.cfg.mail.providers.push({ type: "cloudflare_temp_email", enable: true, api_base: "", api_key: "", admin_email: "", admin_password: "", domain: [], default_domain: "" });
    },

    async saveConfig() {
      this.saving = true;
      try {
        await api("/api/register", { method: "POST", body: this.cfg });
        toast("注册机配置已保存", "success");
      } catch (error) {
        toast(error.message);
      } finally {
        this.saving = false;
      }
    },

    async start() {
      try {
        await api("/api/register", { method: "POST", body: this.cfg });
        this.state = await api("/api/register/start", { method: "POST" });
      } catch (error) {
        toast(error.message);
      }
    },

    async stop() {
      try {
        this.state = await api("/api/register/stop", { method: "POST" });
      } catch (error) {
        toast(error.message);
      }
    },

    async reset() {
      try {
        this.state = await api("/api/register/reset", { method: "POST" });
      } catch (error) {
        toast(error.message);
      }
    },

    async repair() {
      try {
        this.state = await api("/api/register/repair-abnormal", { method: "POST" });
      } catch (error) {
        toast(error.message);
      }
    },
  };
});

/* ---------- 路由与全局状态 ---------- */
const ADMIN = "admin";

/** 路由表：page 对应 index.html 中的 <template id="page-<page>"> 与同名 Alpine 组件，role 为可访问角色，bare 表示不显示侧栏。 */
const routes = {
  "/login": { page: "login", bare: true },
  "/overview": { page: "overview", role: ADMIN },
  "/chat": { page: "chat" },
  "/works": { page: "works" },
  "/public-gallery": { page: "public-gallery" },
  "/accounts": { page: "accounts", role: ADMIN },
  "/proxies": { page: "proxies", role: ADMIN },
  "/register": { page: "register", role: ADMIN },
  "/keys": { page: "keys", role: ADMIN },
  "/cdk": { page: "cdk", role: ADMIN },
  "/gallery": { page: "gallery", role: ADMIN },
  "/logs": { page: "logs", role: ADMIN },
  "/settings": { page: "settings", role: ADMIN },
  "/docs": { page: "docs", role: ADMIN },
};

const adminNav = [
  { group: "创作" },
  { path: "/chat", label: "创作台", icon: "message-circle" },
  { path: "/public-gallery", label: "公共画廊", icon: "compass" },
  { path: "/works", label: "我的作品", icon: "folder-heart" },
  { group: "管理" },
  { path: "/overview", label: "概览", icon: "layout-dashboard" },
  { path: "/accounts", label: "号池", icon: "users-round" },
  { path: "/proxies", label: "代理池", icon: "globe" },
  { path: "/register", label: "注册机", icon: "bot" },
  { path: "/keys", label: "密钥", icon: "key-round" },
  { path: "/cdk", label: "CDK", icon: "ticket" },
  { path: "/gallery", label: "图库", icon: "images" },
  { path: "/logs", label: "日志", icon: "scroll-text" },
  { path: "/settings", label: "设置", icon: "settings-2" },
  { group: "文档" },
  { path: "/docs", label: "API", icon: "book-open" },
];

const userNav = [
  { group: "创作" },
  { path: "/chat", label: "创作台", icon: "message-circle" },
  { path: "/works", label: "我的作品", icon: "folder-heart" },
  { path: "/public-gallery", label: "公共画廊", icon: "compass" },
];

const homeOf = (role) => role === ADMIN ? "/overview" : "/chat";

function parseChangelog(content) {
  return content.split(/^## /m).slice(1).map((block) => {
    const [title, ...lines] = block.split("\n");
    const [version, date = ""] = title.split(" - ");
    const items = lines.flatMap((line) => {
      const match = line.match(/^\+ \[(.+?)\] (.+)$/);
      return match ? [{ type: match[1], content: match[2] }] : [];
    });
    return { version, date, items };
  }).filter((release) => release.items.length);
}

Alpine.store("app", {
  session: session.get(),
  path: "",
  bare: true,
  navOpen: false,
  version: "",
  latest: "",
  releases: [],
  releasesOpen: false,
  checking: false,
  quotaOpen: false,
  quotaLoading: false,
  me: null,
  get admin() {
    return this.session?.role === ADMIN;
  },
  get nav() {
    return !this.bare && Boolean(this.session);
  },
  get navItems() {
    return this.admin ? adminNav : userNav;
  },
  get hasUpdate() {
    const [latest, current] = [this.latest, this.version].map((value) => value.split(".").map(Number));
    const index = latest.findIndex((value, position) => value !== current[position]);
    return Boolean(this.latest) && index >= 0 && latest[index] > current[index];
  },
  async openQuota() {
    this.quotaOpen = true;
    this.quotaLoading = true;
    try {
      this.me = await api("/api/auth/me");
    } catch (error) {
      toast(error.message);
    } finally {
      this.quotaLoading = false;
    }
  },
  async openReleases() {
    this.releasesOpen = true;
    this.checking = true;
    const base = "https://raw.githubusercontent.com/basketikun/chatgpt2api/main";
    try {
      const [version, changelog] = await Promise.all([fetch(`${base}/VERSION`).then((r) => r.text()), fetch(`${base}/CHANGELOG.md`).then((r) => r.text())]);
      this.latest = version.split("\n")[0];
      this.releases = parseChangelog(changelog);
    } catch {
      toast("无法连接 GitHub 获取更新日志", "warning");
    } finally {
      this.checking = false;
    }
  },
  logout() {
    session.clear();
    this.session = null;
    this.me = null;
    Alpine.store("credJobs").reset();
    navigate("/login");
  },
});

const CRED_JOB_STATUS_LABEL = { running: "执行中", completed: "已完成", failed: "失败", canceled: "已取消" };
const CRED_JOB_STATUS_BADGE = { running: "badge-info", completed: "badge-success", failed: "badge-error", canceled: "badge-warning" };
const CRED_ITEM_LABEL = { queued: "排队中", running: "登录中", succeeded: "已入池", failed: "失败", canceled: "已取消" };
const CRED_ITEM_BADGE = { queued: "", running: "badge-info", succeeded: "badge-success", failed: "badge-error", canceled: "badge-warning" };

Alpine.store("credJobs", {
  jobs: [],
  activeId: "",
  modalOpen: false,
  filterStatus: "all",
  dismissed: {},
  canceling: {},
  metaByJob: {},
  pollTimer: null,
  synced: false,
  lastStatusByJob: {},
  lastSucceededByJob: {},
  lastNotifyAt: 0,
  pendingReopenImport: false,

  statusLabel: (s) => CRED_JOB_STATUS_LABEL[s] || s,
  statusBadge: (s) => CRED_JOB_STATUS_BADGE[s] || "",
  itemLabel: (s) => CRED_ITEM_LABEL[s] || s,
  itemBadge: (s) => CRED_ITEM_BADGE[s] || "",
  progress: (job) => (job?.total ? Math.round((job.completed / job.total) * 100) : 0),

  get runningJobs() {
    return this.jobs.filter((j) => j.status === "running");
  },

  get visibleJobs() {
    return this.jobs.filter((j) => j.status === "running" || !this.dismissed[j.id]);
  },

  get primaryJob() {
    return this.runningJobs[0] || this.visibleJobs[0] || null;
  },

  get activeJob() {
    return this.jobs.find((j) => j.id === this.activeId) || this.visibleJobs[0] || this.jobs[0] || null;
  },

  get activeStats() {
    const items = this.activeJob?.items || [];
    let running = 0;
    let queued = 0;
    for (const row of items) {
      if (row.status === "running") running++;
      else if (row.status === "queued") queued++;
    }
    return { running, queued };
  },

  get filteredActiveItems() {
    const items = this.activeJob?.items || [];
    if (this.filterStatus === "running") return items.filter((r) => r.status === "running" || r.status === "queued");
    if (this.filterStatus === "succeeded") return items.filter((r) => r.status === "succeeded");
    if (this.filterStatus === "failed") return items.filter((r) => r.status === "failed" || r.status === "canceled");
    return items;
  },

  get failedRetryItems() {
    const job = this.activeJob;
    if (!job) return [];
    const meta = this.metaByJob[job.id];
    if (!meta?.items?.length) return [];
    return (job.items || [])
      .filter((row) => row.status === "failed" || row.status === "canceled")
      .map((row) => meta.items[row.index])
      .filter(Boolean);
  },

  activeSummary(job) {
    if (!job) return "";
    if (job.status === "running") {
      const active = (job.items || []).filter((r) => r.status === "running");
      if (active.length) {
        const first = active[0];
        const stage = first.stage_label || first.stage || "登录中";
        return active.length > 1 ? `并行 ${active.length} 个 · ${stage}（${first.email}）` : `${stage} · ${first.email}`;
      }
      return `排队中 · 已完成 ${job.completed}/${job.total}`;
    }
    return `成功 ${job.succeeded} · 失败 ${job.failed}${job.canceled ? ` · 取消 ${job.canceled}` : ""}`;
  },

  upsertJob(job) {
    if (!job?.id) return;
    const idx = this.jobs.findIndex((j) => j.id === job.id);
    if (idx >= 0) {
      const next = [...this.jobs];
      next[idx] = job;
      this.jobs = next;
    } else {
      this.jobs = [job, ...this.jobs];
    }
  },

  notifyAccounts(force = false) {
    const now = Date.now();
    if (!force && now - this.lastNotifyAt < 3000) return;
    this.lastNotifyAt = now;
    dispatchEvent(new CustomEvent("cred-jobs-changed"));
  },

  async sync() {
    if (!Alpine.store("app").admin) return;
    try {
      const res = await api("/api/accounts/import/credentials/jobs");
      const list = Array.isArray(res?.jobs) ? res.jobs : [];
      const nextDismissed = { ...this.dismissed };
      let anyFinished = false;
      for (const job of list) {
        const known = Object.prototype.hasOwnProperty.call(this.lastStatusByJob, job.id);
        const prevStatus = this.lastStatusByJob[job.id];
        if (!known && job.status !== "running") {
          nextDismissed[job.id] = true;
        } else if (known && prevStatus === "running" && job.status !== "running") {
          anyFinished = true;
          toast(`账密导入结束：成功 ${job.succeeded}，失败 ${job.failed}${job.canceled ? `，取消 ${job.canceled}` : ""}`, job.failed ? "error" : "info");
        }
        this.lastStatusByJob[job.id] = job.status;
        this.lastSucceededByJob[job.id] = job.succeeded;
      }
      this.dismissed = nextDismissed;
      this.jobs = list;
      this.synced = true;
      if (this.activeId && !list.some((j) => j.id === this.activeId)) {
        this.activeId = this.primaryJob?.id || list[0]?.id || "";
      }
      if (anyFinished) this.notifyAccounts(true);
      this.schedulePoll();
    } catch {
      // 忽略静默同步错误
    }
  },

  async start({ mode, workspace_policy, proxy_id, items }) {
    const { job } = await api("/api/accounts/import/credentials/jobs", {
      method: "POST",
      body: { mode, workspace_policy, proxy_id, items },
    });
    this.metaByJob[job.id] = { mode, workspace_policy, proxy_id, items };
    this.lastStatusByJob[job.id] = job.status;
    this.lastSucceededByJob[job.id] = job.succeeded;
    const nextDismissed = { ...this.dismissed };
    delete nextDismissed[job.id];
    this.dismissed = nextDismissed;
    this.upsertJob(job);
    this.activeId = job.id;
    this.filterStatus = "all";
    this.modalOpen = true;
    this.schedulePoll();
    return job;
  },

  schedulePoll() {
    clearTimeout(this.pollTimer);
    this.pollTimer = null;
    if (!Alpine.store("app").admin || !this.runningJobs.length) return;
    this.pollTimer = setTimeout(() => this.pollTick(), 1200);
  },

  async pollTick() {
    this.pollTimer = null;
    if (!Alpine.store("app").admin) return;
    const targets = this.runningJobs.map((j) => j.id);
    if (!targets.length) return;
    let anyFinished = false;
    let anySucceededDelta = false;
    await Promise.all(targets.map(async (id) => {
      try {
        const { job } = await api(`/api/accounts/import/credentials/jobs/${id}`);
        const prevStatus = this.lastStatusByJob[id];
        const prevSucceeded = this.lastSucceededByJob[id] ?? 0;
        this.upsertJob(job);
        this.lastStatusByJob[id] = job.status;
        this.lastSucceededByJob[id] = job.succeeded;
        if (job.succeeded > prevSucceeded) anySucceededDelta = true;
        if (prevStatus === "running" && job.status !== "running") {
          anyFinished = true;
          toast(`账密导入结束：成功 ${job.succeeded}，失败 ${job.failed}${job.canceled ? `，取消 ${job.canceled}` : ""}`, job.failed ? "error" : "info");
        }
      } catch {
        // 单次轮询失败时等待下次重试
      }
    }));
    if (anyFinished) this.notifyAccounts(true);
    else if (anySucceededDelta) this.notifyAccounts(false);
    this.schedulePoll();
  },

  async openJob(id) {
    const targetId = id || this.primaryJob?.id || this.jobs[0]?.id || "";
    if (!targetId) return;
    this.activeId = targetId;
    this.filterStatus = "all";
    this.modalOpen = true;
    await this.refreshJob(targetId);
  },

  async selectJob(id) {
    if (!id) return;
    this.activeId = id;
    this.filterStatus = "all";
    await this.refreshJob(id);
  },

  async refreshJob(id) {
    if (!id || !Alpine.store("app").admin) return;
    try {
      const { job } = await api(`/api/accounts/import/credentials/jobs/${id}`);
      this.upsertJob(job);
      this.lastStatusByJob[id] = job.status;
      this.lastSucceededByJob[id] = job.succeeded;
      this.schedulePoll();
    } catch {
      // 忽略已过期任务
    }
  },

  closeModal() {
    this.modalOpen = false;
  },

  dismiss(id) {
    const job = this.jobs.find((j) => j.id === id);
    if (!job || job.status === "running") return;
    this.dismissed = { ...this.dismissed, [id]: true };
  },

  async cancel(id) {
    const job = this.jobs.find((j) => j.id === id);
    if (!job || job.status !== "running") return;
    const confirmed = await confirmDialog({
      title: "取消账密登录任务",
      text: "已入池的账号会保留，尚未完成的账号将停止登录。",
      ok: "取消任务",
    });
    if (!confirmed) return;
    this.canceling = { ...this.canceling, [id]: true };
    try {
      const { job: updated } = await api(`/api/accounts/import/credentials/jobs/${id}`, { method: "DELETE" });
      this.upsertJob(updated);
      this.lastStatusByJob[id] = updated.status;
      this.lastSucceededByJob[id] = updated.succeeded;
      this.notifyAccounts(true);
      this.schedulePoll();
    } catch (error) {
      toast(error.message);
    } finally {
      const next = { ...this.canceling };
      delete next[id];
      this.canceling = next;
    }
  },

  async retryFailed(id) {
    const meta = this.metaByJob[id];
    const items = this.failedRetryItems;
    if (!meta || !items.length) return;
    try {
      await this.start({
        mode: meta.mode,
        workspace_policy: meta.workspace_policy,
        proxy_id: meta.proxy_id,
        items,
      });
    } catch (error) {
      toast(error.message);
    }
  },

  continueImport() {
    this.modalOpen = false;
    if (Alpine.store("app").path === "/accounts") {
      dispatchEvent(new CustomEvent("open-cred-import"));
    } else {
      this.pendingReopenImport = true;
      navigate("/accounts");
    }
  },

  reset() {
    clearTimeout(this.pollTimer);
    this.pollTimer = null;
    this.jobs = [];
    this.activeId = "";
    this.modalOpen = false;
    this.filterStatus = "all";
    this.dismissed = {};
    this.canceling = {};
    this.metaByJob = {};
    this.synced = false;
    this.lastStatusByJob = {};
    this.lastSucceededByJob = {};
    this.pendingReopenImport = false;
  },
});

Alpine.store("toast", { items: [] });

Alpine.store("confirm", {
  open: false,
  title: "",
  text: "",
  ok: "",
  danger: true,
  resolve: null,
  done(result) {
    this.open = false;
    this.resolve(result);
  },
});

Alpine.store("lightbox", {
  open: false,
  images: [],
  index: 0,
  scale: 1,
  x: 0,
  y: 0,
  dragging: false,
  dragStart: { x: 0, y: 0, ox: 0, oy: 0 },
  wheelAt: 0,
  resetTransform() {
    this.scale = 1;
    this.x = 0;
    this.y = 0;
    this.dragging = false;
  },
  close() {
    this.open = false;
    this.resetTransform();
  },
  go(idx) {
    if (idx < 0 || idx >= this.images.length) return;
    this.index = idx;
    this.resetTransform();
  },
  step(delta) {
    this.go(this.index + delta);
  },
  toggleZoom() {
    if (this.scale > 1) this.resetTransform();
    else { this.scale = 2.5; this.x = 0; this.y = 0; }
  },
  onWheel(event) {
    if (!this.open) return;
    if (event.ctrlKey || this.scale > 1) {
      const next = Math.min(4, Math.max(1, this.scale * (event.deltaY < 0 ? 1.18 : 0.85)));
      this.scale = next;
      if (next === 1) { this.x = 0; this.y = 0; }
      return;
    }
    const now = Date.now();
    if (now - this.wheelAt < 260) return;
    this.wheelAt = now;
    if (event.deltaY > 0) this.step(1);
    else if (event.deltaY < 0) this.step(-1);
  },
  onDown(event) {
    if (this.scale <= 1) return;
    this.dragging = true;
    this.dragStart = { x: event.clientX, y: event.clientY, ox: this.x, oy: this.y };
  },
  onMove(event) {
    if (!this.dragging) return;
    this.x = this.dragStart.ox + (event.clientX - this.dragStart.x);
    this.y = this.dragStart.oy + (event.clientY - this.dragStart.y);
  },
  onUp() {
    this.dragging = false;
  },
});

Alpine.magic("time", () => fmtTime);
Alpine.magic("short", () => fmtShort);
Alpine.magic("num", () => fmtNumber);
Alpine.magic("bytes", () => fmtBytes);
Alpine.magic("duration", () => fmtDuration);
Alpine.magic("md", () => markdown);
Alpine.magic("copy", (el) => (text) => copyText(text, el));
Alpine.magic("go", () => navigate);

/** 切换页面：校验登录与角色后加载页面模板和脚本，渲染进主内容区。 */
function navigate(target, replace = false) {
  const app = Alpine.store("app");
  app.session = session.get();
  let path = target;
  const route = routes[path];
  if (!app.session) path = "/login";
  else if (!route || path === "/login" || (route.role && route.role !== app.session.role)) path = homeOf(app.session.role);
  history[replace || path !== target ? "replaceState" : "pushState"](null, "", path);
  app.path = path;
  const { page, bare = false } = routes[path];
  app.bare = bare;
  document.getElementById("view").innerHTML = document.getElementById(`page-${page}`).innerHTML;
  document.getElementById("view").scrollTop = 0;
  if (app.admin && !Alpine.store("credJobs").synced) Alpine.store("credJobs").sync();
}

document.addEventListener("click", (event) => {
  const link = event.target.closest("a[href^='/']");
  if (!link || link.target || link.hasAttribute("download") || event.metaKey || event.ctrlKey) return;
  event.preventDefault();
  navigate(link.getAttribute("href"));
});

addEventListener("popstate", () => location.pathname !== Alpine.store("app").path && navigate(location.pathname, true));

window.Alpine = Alpine;
Alpine.start();
fetch("/version").then((response) => response.json()).then((data) => Alpine.store("app").version = data.version);
navigate(location.pathname, true);

