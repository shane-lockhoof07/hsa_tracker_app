<template>
  <div>
    <h1 class="text-h5 mb-4">Administration</h1>
    <v-alert v-if="msg" :type="msgType" variant="tonal" class="mb-4" closable @click:close="msg = ''">{{ msg }}</v-alert>
    <v-tabs v-model="tab" class="mb-4">
      <v-tab value="people">People</v-tab>
      <v-tab value="ai">AI</v-tab>
      <v-tab value="jobs">Overnight</v-tab>
      <v-tab value="audit" @click="loadAudit">Audit log</v-tab>
      <v-tab value="update">Updates</v-tab>
    </v-tabs>

    <v-window v-model="tab">
      <!-- People -->
      <v-window-item value="people">
        <v-table density="compact">
          <thead><tr><th>User</th><th>Role</th><th>Active</th><th>Last sign-in</th><th></th></tr></thead>
          <tbody>
            <tr v-for="u in users" :key="u.id">
              <td>{{ u.display_name }} <span class="text-caption">@{{ u.username }}</span></td>
              <td style="width: 150px">
                <v-select :model-value="u.role" :items="['admin', 'member']" density="compact" hide-details @update:model-value="(role) => updateUser(u, { role })" />
              </td>
              <td><v-switch :model-value="u.is_active" density="compact" hide-details color="green" @update:model-value="(v) => updateUser(u, { is_active: v })" /></td>
              <td class="text-caption">{{ u.last_login_at ? new Date(u.last_login_at).toLocaleString() : "never" }}</td>
              <td><v-btn size="small" variant="text" @click="resetFor = u">Reset password</v-btn></td>
            </tr>
          </tbody>
        </v-table>
        <v-card class="mt-4" variant="outlined">
          <v-card-title class="text-subtitle-1">Add a person</v-card-title>
          <v-card-text>
            <v-form class="d-flex flex-wrap ga-2" @submit.prevent="createUser">
              <v-text-field v-model="nu.username" label="Username" density="compact" hide-details />
              <v-text-field v-model="nu.display_name" label="Name" density="compact" hide-details />
              <v-text-field v-model="nu.password" label="Password (10+)" type="password" autocomplete="new-password" density="compact" hide-details />
              <v-select v-model="nu.role" :items="['member', 'admin']" density="compact" hide-details style="max-width: 140px" />
              <v-btn type="submit" color="purple-darken-2" :disabled="!nu.username || !nu.display_name || nu.password.length < 10">Add</v-btn>
            </v-form>
            <div class="text-caption mt-2">Then add them to an HSA account from its Members list.</div>
          </v-card-text>
        </v-card>
        <v-dialog :model-value="!!resetFor" max-width="420" @update:model-value="resetFor = null">
          <v-card v-if="resetFor" :title="`New password for ${resetFor.username}`">
            <v-card-text>
              <v-text-field v-model="resetPw" type="password" label="Password (10+)" autocomplete="new-password" />
              <div class="text-caption">Signs them out everywhere.</div>
            </v-card-text>
            <v-card-actions>
              <v-btn :disabled="resetPw.length < 10" color="purple-darken-2" @click="doReset">Set password</v-btn>
            </v-card-actions>
          </v-card>
        </v-dialog>
      </v-window-item>

      <!-- AI -->
      <v-window-item value="ai">
        <AdminAI :users="users" @message="say" />
      </v-window-item>

      <!-- Overnight -->
      <v-window-item value="jobs">
        <v-card variant="outlined">
          <v-card-text v-if="jobs">
            <p class="mb-3">
              Each upload is read right away by the fast model. Overnight, the strong model re-reads it; if a job's
              deadline passes first, it runs anyway.
            </p>
            <div class="mb-3">
              Pending {{ jobs.counts.pending || 0 }} · running {{ jobs.counts.running || 0 }} · done {{ jobs.counts.done || 0 }} ·
              failed {{ jobs.counts.failed || 0 }} · window {{ jobs.window_open_now ? "open now" : "closed now" }}
            </div>
            <v-form class="d-flex flex-wrap ga-2 align-center" @submit.prevent="saveSchedule">
              <v-text-field v-model="sched.start" label="From" type="time" density="compact" hide-details style="max-width: 140px" />
              <v-text-field v-model="sched.end" label="To" type="time" density="compact" hide-details style="max-width: 140px" />
              <v-autocomplete v-model="sched.timezone" :items="zones" label="Time zone" density="compact" hide-details style="min-width: 260px" />
              <v-btn type="submit" color="purple-darken-2">Save</v-btn>
              <v-btn variant="outlined" @click="runNow">Run queued jobs now</v-btn>
            </v-form>
          </v-card-text>
        </v-card>
      </v-window-item>

      <!-- Audit -->
      <v-window-item value="audit">
        <v-table density="compact">
          <thead><tr><th>When</th><th>Action</th><th>Who</th><th>Target</th><th>Detail</th></tr></thead>
          <tbody>
            <tr v-for="e in audit" :key="e.id">
              <td class="text-caption">{{ new Date(e.at).toLocaleString() }}</td>
              <td>{{ e.action }}</td>
              <td class="text-caption">{{ nameOf(e.actor_id) }}</td>
              <td class="text-caption">{{ e.target_type }} {{ e.target_id ? nameOf(e.target_id) : "" }}</td>
              <td class="text-caption"><code>{{ JSON.stringify(e.detail) }}</code></td>
            </tr>
          </tbody>
        </v-table>
      </v-window-item>

      <!-- Updates -->
      <v-window-item value="update">
        <UpdatePanel />
      </v-window-item>
    </v-window>
  </div>
</template>

<script setup>
import { onMounted, reactive, ref } from "vue";
import { api } from "../services/api";
import AdminAI from "../components/AdminAI.vue";
import UpdatePanel from "../components/UpdatePanel.vue";

const tab = ref("people");
const users = ref([]);
const nu = reactive({ username: "", display_name: "", password: "", role: "member" });
const resetFor = ref(null);
const resetPw = ref("");
const jobs = ref(null);
const sched = reactive({ start: "01:00", end: "06:00", timezone: "UTC" });
const audit = ref([]);
const msg = ref("");
const msgType = ref("success");

// Every IANA zone the browser knows; the server validates whatever is sent.
const zones = (() => {
  try {
    return Intl.supportedValuesOf("timeZone");
  } catch {
    return ["UTC", "America/Denver", "America/Chicago", "America/New_York", "America/Los_Angeles"];
  }
})();

function say(text, type = "success") {
  msg.value = text;
  msgType.value = type;
}

async function run(fn, okText) {
  try {
    await fn();
    if (okText) say(okText);
  } catch (e) {
    say(e.message, "error");
  }
}

const loadUsers = () => run(async () => (users.value = await api.users()));
const updateUser = (u, changes) => run(async () => {
  await api.updateUser(u.id, changes);
  await loadUsers();
}, "Saved.");
const createUser = () => run(async () => {
  await api.createUser({ ...nu, username: nu.username.trim().toLowerCase() });
  Object.assign(nu, { username: "", display_name: "", password: "", role: "member" });
  await loadUsers();
}, "Added.");
const doReset = () => run(async () => {
  await api.resetPassword(resetFor.value.id, resetPw.value);
  resetFor.value = null;
  resetPw.value = "";
}, "Password set; they've been signed out everywhere.");

async function loadJobs() {
  await run(async () => {
    jobs.value = await api.jobs();
    const [start, end] = jobs.value.window.split("-");
    Object.assign(sched, { start, end, timezone: jobs.value.timezone });
  });
}
const saveSchedule = () => run(async () => {
  jobs.value = await api.setSchedule(`${sched.start}-${sched.end}`, sched.timezone);
}, "Schedule saved.");
const runNow = () => run(async () => {
  const r = await api.runNow();
  await loadJobs();
  say(`${r.queued_now} job(s) will run within a minute.`);
});

const loadAudit = () => run(async () => (audit.value = await api.audit({ limit: 200 })));
const nameOf = (id) => users.value.find((u) => u.id === id)?.username || (id ? id.slice(0, 8) : "system");

onMounted(() => {
  loadUsers();
  loadJobs();
});
</script>
