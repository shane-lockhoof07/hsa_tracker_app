<template>
  <div>
    <h1 class="text-h5 mb-4">Account</h1>
    <v-alert v-if="msg" :type="msgType" variant="tonal" class="mb-4" closable @click:close="msg = ''">{{ msg }}</v-alert>

    <v-row>
      <v-col cols="12" md="6">
        <v-card class="mb-4">
          <v-card-title>{{ session.user.display_name }} <span class="text-caption">@{{ session.user.username }}</span></v-card-title>
          <v-card-text>
            <div v-if="usage" class="mb-4">
              AI this month: <strong>{{ dollars(usage.spent_usd) }}</strong> of {{ dollars(usage.limit_usd) }}
              ({{ usage.calls }} readings)
              <v-progress-linear :model-value="(usage.spent_usd / Math.max(usage.limit_usd, 0.01)) * 100" color="purple" class="mt-1" />
            </div>
            <v-form @submit.prevent="changePassword">
              <div class="text-subtitle-2 mb-2">Change password</div>
              <v-text-field v-model="pw.current" label="Current password" type="password" autocomplete="current-password" density="compact" />
              <v-text-field v-model="pw.next" label="New password (10+ characters)" type="password" autocomplete="new-password" density="compact" />
              <v-btn type="submit" :disabled="!pw.current || pw.next.length < 10">Change password</v-btn>
            </v-form>
            <v-divider class="my-4" />
            <v-btn variant="outlined" color="red" @click="everywhere">Sign out on every device</v-btn>
          </v-card-text>
        </v-card>
      </v-col>

      <v-col cols="12" md="6">
        <v-card class="mb-4">
          <v-card-title>HSA accounts</v-card-title>
          <v-list density="compact">
            <v-list-item v-for="a in session.accounts" :key="a.id" :title="a.name" :subtitle="`${a.my_role} · ${a.members} members · ${a.receipts} receipts`">
              <template #append>
                <v-btn size="small" variant="text" @click="openMembers(a)">Members</v-btn>
              </template>
            </v-list-item>
          </v-list>
          <v-card-text>
            <v-form class="d-flex ga-2" @submit.prevent="create">
              <v-text-field v-model="newName" label="New account, e.g. Family HSA" density="compact" hide-details />
              <v-btn type="submit" :disabled="!newName.trim()">Create</v-btn>
            </v-form>
          </v-card-text>
        </v-card>

        <v-card v-if="managing">
          <v-card-title class="d-flex align-center">
            {{ managing.name }}
            <v-spacer />
            <v-btn icon="mdi-close" variant="text" size="small" @click="managing = null" />
          </v-card-title>
          <v-card-text>
            <v-form v-if="managing.my_role === 'owner'" class="d-flex ga-2 mb-3" @submit.prevent="rename">
              <v-text-field v-model="rename_" label="Name" density="compact" hide-details />
              <v-btn type="submit" :disabled="!rename_.trim() || rename_ === managing.name">Rename</v-btn>
            </v-form>
            <v-table density="compact">
              <tbody>
                <tr v-for="m in members" :key="m.user_id">
                  <td>{{ m.display_name }} <span class="text-caption">@{{ m.username }}</span></td>
                  <td style="width: 170px">
                    <v-select
                      v-if="managing.my_role === 'owner'"
                      :model-value="m.role"
                      :items="roles"
                      density="compact"
                      hide-details
                      @update:model-value="(role) => setRole(m, role)"
                    />
                    <span v-else>{{ m.role }}</span>
                  </td>
                  <td class="text-end">
                    <v-btn
                      v-if="managing.my_role === 'owner' && m.user_id !== session.user.id"
                      icon="mdi-account-remove"
                      size="small"
                      variant="text"
                      :aria-label="`Remove ${m.username}`"
                      @click="removeMember(m)"
                    />
                  </td>
                </tr>
              </tbody>
            </v-table>
            <v-form v-if="managing.my_role === 'owner'" class="d-flex ga-2 mt-3" @submit.prevent="addMember">
              <v-text-field v-model="add.username" label="Username" density="compact" hide-details />
              <v-select v-model="add.role" :items="roles" density="compact" hide-details style="max-width: 150px" />
              <v-btn type="submit" :disabled="!add.username">Add</v-btn>
            </v-form>
            <div class="text-caption mt-2">Owners manage members; contributors upload and edit; viewers only read.</div>
            <v-btn class="mt-3" variant="text" color="red" size="small" @click="leave">Leave this account</v-btn>
          </v-card-text>
        </v-card>
      </v-col>
    </v-row>
  </div>
</template>

<script setup>
import { onMounted, reactive, ref } from "vue";
import { useRouter } from "vue-router";
import { api } from "../services/api";
import { session } from "../stores/session";
import { dollars } from "../format";

const router = useRouter();
const roles = ["owner", "contributor", "viewer"];
const usage = ref(null);
const pw = reactive({ current: "", next: "" });
const newName = ref("");
const managing = ref(null);
const members = ref([]);
const rename_ = ref("");
const add = reactive({ username: "", role: "contributor" });
const msg = ref("");
const msgType = ref("success");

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

const changePassword = () =>
  run(async () => {
    await api.changePassword(pw.current, pw.next);
    pw.current = pw.next = "";
  }, "Password changed. Other devices were signed out.");

const everywhere = () =>
  run(async () => {
    await api.logoutEverywhere();
    session.forget();
    router.push("/login");
  });

const create = () =>
  run(async () => {
    const a = await api.createAccount(newName.value.trim());
    newName.value = "";
    await session.refreshAccounts();
    session.select(a.id);
  }, "Account created.");

async function openMembers(a) {
  managing.value = a;
  rename_.value = a.name;
  await run(async () => (members.value = await api.members(a.id)));
}

const rename = () =>
  run(async () => {
    await api.renameAccount(managing.value.id, rename_.value.trim());
    await session.refreshAccounts();
    managing.value = session.accounts.find((a) => a.id === managing.value.id);
  }, "Renamed.");

const addMember = () =>
  run(async () => {
    members.value = await api.addMember(managing.value.id, add.username.trim().toLowerCase(), add.role);
    add.username = "";
  }, "Added.");

const setRole = (m, role) =>
  run(async () => (members.value = await api.setMemberRole(managing.value.id, m.user_id, role)), "Role changed.");

const removeMember = (m) =>
  run(async () => (members.value = await api.removeMember(managing.value.id, m.user_id)), "Removed.");

const leave = () =>
  run(async () => {
    await api.leaveAccount(managing.value.id);
    managing.value = null;
    await session.refreshAccounts();
  }, "You left the account.");

onMounted(() => run(async () => (usage.value = await api.myUsage())));
</script>
