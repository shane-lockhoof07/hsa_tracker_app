// Who is signed in, their accounts, and the account being viewed.
import { reactive } from "vue";
import { api } from "../services/api";

const CURRENT = "hsa.currentAccount";

function remembered() {
  try {
    return Number(localStorage.getItem(CURRENT)) || null;
  } catch {
    return null;
  }
}

export const session = reactive({
  loaded: false,
  demo: false,
  user: null,
  accounts: [],
  currentId: remembered(),

  get current() {
    return this.accounts.find((a) => a.id === this.currentId) || this.accounts[0] || null;
  },
  get canWrite() {
    const r = this.current?.my_role;
    return r === "owner" || r === "contributor";
  },
  get isOwner() {
    return this.current?.my_role === "owner";
  },
  get isAdmin() {
    return this.user?.role === "admin";
  },

  async load() {
    api.demo().then((d) => (this.demo = !!d?.enabled)).catch(() => {});
    try {
      const me = await api.me();
      this.user = me.user;
      this.accounts = me.accounts;
    } catch {
      this.user = null;
      this.accounts = [];
    }
    this.loaded = true;
  },

  async refreshAccounts() {
    this.accounts = await api.accounts();
  },

  select(id) {
    this.currentId = id;
    try {
      localStorage.setItem(CURRENT, String(id));
    } catch {
      /* storage blocked: the choice just isn't remembered */
    }
  },

  async login(username, password) {
    const me = await api.login(username, password);
    this.user = me.user;
    this.accounts = me.accounts;
  },

  // Forget everything about this person on this device.
  forget() {
    this.user = null;
    this.accounts = [];
    this.currentId = null;
    try {
      localStorage.removeItem(CURRENT);
    } catch {
      /* nothing to clear */
    }
  },

  async logout() {
    try {
      await api.logout();
    } finally {
      this.forget();
    }
  },
});
