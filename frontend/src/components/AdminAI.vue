<template>
  <div>
    <!-- Providers -->
    <v-card variant="outlined" class="mb-4">
      <v-card-title class="text-subtitle-1">Providers</v-card-title>
      <v-alert v-if="!canSaveKeys" type="warning" variant="tonal" class="mx-4">
        The server has no master key (HSA_MASTER_KEYS), so API keys can't be saved here yet.
      </v-alert>
      <v-table density="compact">
        <tbody>
          <tr v-for="p in providers" :key="p.id">
            <td>{{ p.name }}</td>
            <td class="text-caption">{{ p.kind }}</td>
            <td class="text-caption">{{ p.base_url || (p.kind === "anthropic" ? "api.anthropic.com" : "") }}</td>
            <td class="text-caption">{{ p.has_key ? `key …${p.key_last4}` : "no key" }}</td>
            <td class="text-end">
              <v-btn size="small" variant="text" @click="test(p)">Test</v-btn>
              <v-btn size="small" variant="text" @click="editKey = { ...p, api_key: '' }">Change key</v-btn>
              <v-btn size="small" variant="text" color="red" @click="remove(p)">Delete</v-btn>
            </td>
          </tr>
        </tbody>
      </v-table>
      <v-card-text>
        <v-form class="d-flex flex-wrap ga-2" @submit.prevent="create">
          <v-text-field v-model="np.name" label="Name" density="compact" hide-details style="max-width: 160px" />
          <v-select v-model="np.kind" :items="kinds" item-title="label" item-value="value" density="compact" hide-details style="max-width: 230px" />
          <v-text-field v-if="np.kind === 'openai_compatible'" v-model="np.base_url" label="Base URL, e.g. https://api.openai.com/v1" density="compact" hide-details />
          <v-text-field v-if="np.kind === 'model_hub'" v-model="np.base_url" label="Base URL (blank: in-cluster model-hub)" density="compact" hide-details />
          <v-text-field v-if="np.kind !== 'tesseract'" v-model="np.api_key" :label="np.kind === 'model_hub' ? 'App token (mh_…)' : 'API key'" type="password" autocomplete="off" density="compact" hide-details />
          <v-btn type="submit" :disabled="!np.name">Add</v-btn>
        </v-form>
        <div class="text-caption mt-2">
          Keys are stored encrypted and never shown again. A local model (Ollama on your network) needs its host in
          the server's OUTBOUND_ALLOW_HOSTS. For model-hub, make a token with
          <code>model-hub client-add hsa --role app</code>; its models run one at a time on the home GPU.
        </div>
      </v-card-text>
    </v-card>

    <!-- Routes -->
    <v-card v-for="r in routes" :key="r.route" variant="outlined" class="mb-4">
      <v-card-title class="text-subtitle-1">Reading receipts</v-card-title>
      <v-card-subtitle>{{ r.description }}</v-card-subtitle>
      <v-card-text>
        <v-radio-group v-model="draft.policy" inline hide-details class="mb-2">
          <v-radio label="Fast now, strong overnight" value="fast_then_refine" />
          <v-radio label="Strong only" value="strong_only" />
          <v-radio label="Fast only" value="fast_only" />
        </v-radio-group>
        <v-row>
          <v-col v-for="t in ['fast', 'strong']" :key="t" cols="12" md="6">
            <div class="text-subtitle-2 mb-1">{{ t === "fast" ? "Fast (at upload)" : "Strong (overnight)" }}</div>
            <div class="text-caption mb-2">
              Now: {{ r[t].provider_name || "not configured" }} · {{ r[t].model }}<span v-if="r[t].problem"> · {{ r[t].problem }}</span>
            </div>
            <v-select v-model="draft[t + '_provider_id']" :items="providerChoices" label="Provider" density="compact" clearable />
            <v-text-field v-model="draft[t + '_model']" :placeholder="r['default_' + t + '_model']" label="Model" density="compact" />
            <v-select v-model="draft[t + '_effort']" :items="['', 'low', 'medium', 'high', 'xhigh', 'max']" label="Effort" density="compact" />
            <v-select
              v-if="canFallback(t)"
              v-model="draft[t + '_fallback']"
              :items="fallbackChoices(t)"
              label="If the model declines"
              density="compact"
            />
          </v-col>
        </v-row>
        <v-btn color="purple-darken-2" @click="saveRoute(r.route)">Save</v-btn>
      </v-card-text>
    </v-card>

    <!-- Limits -->
    <v-card v-if="limits" variant="outlined">
      <v-card-title class="text-subtitle-1">Monthly AI limits</v-card-title>
      <v-card-text>
        <div class="mb-2">This month: {{ dollars(limits.total.spent_usd) }} across {{ limits.total.calls }} calls ({{ limits.total.failed }} failed). Prices as of {{ limits.total.prices_as_of }}; estimates, not the invoice.</div>
        <v-form class="d-flex ga-2 mb-3" @submit.prevent="setDefault">
          <v-text-field v-model.number="defaultUsd" label="Default per person" type="number" step="0.5" prefix="$" density="compact" hide-details style="max-width: 200px" />
          <v-btn type="submit">Save</v-btn>
        </v-form>
        <v-table density="compact">
          <tbody>
            <tr v-for="u in limits.users" :key="u.user_id">
              <td>{{ u.display_name }}</td>
              <td>{{ dollars(u.usage.spent_usd) }} of {{ dollars(u.usage.limit_usd) }}{{ u.usage.own_limit ? "" : " (default)" }}</td>
              <td style="width: 260px" class="d-flex ga-1 align-center">
                <v-text-field v-model.number="own[u.user_id]" type="number" step="0.5" prefix="$" density="compact" hide-details />
                <v-btn size="small" variant="text" @click="setOwn(u, own[u.user_id])">Set</v-btn>
                <v-btn size="small" variant="text" @click="setOwn(u, null)">Default</v-btn>
              </td>
            </tr>
          </tbody>
        </v-table>
      </v-card-text>
    </v-card>

    <v-dialog :model-value="!!editKey" max-width="420" @update:model-value="editKey = null">
      <v-card v-if="editKey" :title="`New key for ${editKey.name}`">
        <v-card-text><v-text-field v-model="editKey.api_key" type="password" label="API key" autocomplete="off" /></v-card-text>
        <v-card-actions><v-btn color="purple-darken-2" :disabled="!editKey.api_key" @click="saveKey">Save</v-btn></v-card-actions>
      </v-card>
    </v-dialog>
  </div>
</template>

<script setup>
import { computed, onMounted, reactive, ref } from "vue";
import { api } from "../services/api";
import { dollars } from "../format";

defineProps({ users: { type: Array, default: () => [] } });
const emit = defineEmits(["message"]);

const kinds = [
  { label: "Anthropic", value: "anthropic" },
  { label: "model-hub (home GPU queue)", value: "model_hub" },
  { label: "OpenAI-compatible (incl. local)", value: "openai_compatible" },
  { label: "Basic OCR (Tesseract, no AI)", value: "tesseract" },
];
const providers = ref([]);
const canSaveKeys = ref(true);
const np = reactive({ name: "", kind: "anthropic", base_url: "", api_key: "" });
const editKey = ref(null);
const routes = ref([]);
const fallbackCapable = ref([]);
const draft = reactive({});
const limits = ref(null);
const defaultUsd = ref(5);
const own = reactive({});

const providerChoices = computed(() => providers.value.map((p) => ({ title: `${p.name} (${p.kind})`, value: p.id })));

function kindOf(t) {
  const p = providers.value.find((x) => x.id === draft[t + "_provider_id"]);
  return p ? p.kind : "anthropic";
}
function modelOf(t, r = routes.value[0]) {
  return draft[t + "_model"] || r?.["default_" + t + "_model"];
}
// Follows the unsaved choices, so the control appears as soon as a
// fallback-capable model is picked.
function canFallback(t) {
  return kindOf(t) === "anthropic" && fallbackCapable.value.includes(modelOf(t));
}
function fallbackChoices(t) {
  const others = fallbackCapable.value.filter((m) => m !== modelOf(t)).map((m) => ({ title: `Fall back to ${m}`, value: m }));
  return [{ title: "Automatic (recommended)", value: "default" }, { title: "Off", value: "off" }, ...others];
}

async function run(fn, okText) {
  try {
    await fn();
    if (okText) emit("message", okText);
  } catch (e) {
    emit("message", e.message, "error");
  }
}

async function load() {
  const p = await api.providers();
  providers.value = p.providers;
  canSaveKeys.value = p.can_save_keys;
  const r = await api.routes();
  routes.value = r.routes;
  fallbackCapable.value = r.fallback_capable_models;
  const route = r.routes[0];
  if (route) {
    Object.assign(draft, { policy: route.policy });
    for (const t of ["fast", "strong"]) {
      const v = route[t];
      draft[t + "_provider_id"] = v.source === "database" ? v.provider_id : null;
      draft[t + "_model"] = v.model === route["default_" + t + "_model"] ? "" : v.model;
      draft[t + "_effort"] = v.effort || "";
      draft[t + "_fallback"] = v.fallback || "default";
    }
  }
  limits.value = await api.limits();
  defaultUsd.value = limits.value.default_usd;
}

const create = () => run(async () => {
  const body = { name: np.name.trim(), kind: np.kind };
  if (np.kind === "openai_compatible" || np.kind === "model_hub") body.base_url = np.base_url.trim();
  if (np.kind !== "tesseract" && np.api_key) body.api_key = np.api_key;
  await api.createProvider(body);
  Object.assign(np, { name: "", base_url: "", api_key: "" });
  await load();
}, "Provider added.");
const saveKey = () => run(async () => {
  await api.updateProvider(editKey.value.id, { api_key: editKey.value.api_key });
  editKey.value = null;
  await load();
}, "Key saved.");
const remove = (p) => run(async () => {
  await api.deleteProvider(p.id);
  await load();
}, "Deleted.");
const test = (p) => run(async () => {
  const suggested = { anthropic: "claude-haiku-5-5", model_hub: "gemma4:26b" }[p.kind] || "";
  const model = p.kind === "tesseract" ? "" : prompt(`Model to test on ${p.name}`, suggested);
  if (model === null) return;
  const r = await api.testProvider(p.id, model);
  emit("message", r.ok ? `${p.name}: works.` : `${p.name}: failed (${r.error_class}).`, r.ok ? "success" : "error");
});
const saveRoute = (route) => run(async () => {
  const body = { ...draft };
  for (const t of ["fast", "strong"]) if (!canFallback(t)) body[t + "_fallback"] = "";
  await api.saveRoute(route, body);
  await load();
}, "Saved.");
const setDefault = () => run(async () => {
  limits.value = await api.setDefaultLimit(Number(defaultUsd.value));
}, "Default limit saved.");
const setOwn = (u, usd) => run(async () => {
  limits.value = await api.setUserLimit(u.user_id, usd === null || usd === "" ? null : Number(usd));
}, "Limit saved.");

onMounted(() => run(load));
</script>
