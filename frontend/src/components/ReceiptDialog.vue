<template>
  <v-dialog :model-value="true" max-width="1100" scrollable @update:model-value="$emit('close')">
    <v-card v-if="r">
      <v-card-title class="d-flex align-center ga-2">
        <span>{{ r.vendor || "Unknown vendor" }}</span>
        <v-chip :color="statusColor(r.hsa_status)" size="small" label>{{ r.hsa_status }}</v-chip>
        <v-chip v-if="r.deleted_at" color="red" size="small" label>Deleted</v-chip>
        <v-chip v-if="r.locked" color="green" size="small" label prepend-icon="mdi-check-decagram">Checked</v-chip>
        <v-spacer />
        <v-btn icon="mdi-close" variant="text" aria-label="Close" @click="$emit('close')" />
      </v-card-title>

      <v-card-text>
        <v-alert v-if="error" type="error" variant="tonal" class="mb-3">{{ error }}</v-alert>

        <!-- Why it's flagged, and what to do about it -->
        <v-alert v-if="r.needs_review" type="warning" variant="tonal" class="mb-3">
          <div class="font-weight-medium">{{ reviewLabel(r) }}</div>
          <div v-if="suggestion" class="mt-2">
            Suggested: <strong>{{ suggestion.vendor }}</strong>, {{ suggestion.date }},
            <strong>{{ dollars(suggestion.total) }}</strong>, {{ suggestion.status }}
          </div>
          <div v-if="canEdit" class="mt-3 d-flex ga-2 flex-wrap">
            <template v-if="suggestion">
              <v-btn color="green" variant="flat" size="small" :loading="busy" @click="decide('accept')">Use the suggestion</v-btn>
              <v-btn variant="outlined" size="small" :loading="busy" @click="decide('dismiss')">Keep mine</v-btn>
            </template>
            <v-btn v-else color="green" variant="flat" size="small" :loading="busy" @click="confirm">Looks right</v-btn>
          </div>
        </v-alert>

        <v-row>
          <v-col cols="12" md="5">
            <div class="preview">
              <!-- A small copy; the link opens the photo itself, to zoom in on -->
              <a v-if="r.has_image && !imageFailed" :href="api.fileUrl(r.id)" target="_blank" rel="noopener" title="Open the full-size photo">
                <img :src="api.previewUrl(r.id)" alt="The receipt" @error="imageFailed = true" />
              </a>
              <div v-else-if="r.has_image" class="text-center pa-6">
                <v-icon size="48">mdi-file-pdf-box</v-icon>
                <div class="my-2">This receipt is a PDF.</div>
                <v-btn :href="api.fileUrl(r.id)" target="_blank" rel="noopener" variant="outlined">Open it</v-btn>
              </div>
              <div v-else class="pa-6 text-medium-emphasis">No file</div>
            </div>
          </v-col>

          <v-col cols="12" md="7">
            <v-form :disabled="!canEdit" @submit.prevent="save">
              <v-text-field v-model="form.vendor" label="Vendor" density="compact" />
              <div class="d-flex ga-3">
                <v-text-field v-model="form.date" label="Date" type="date" density="compact" />
                <v-text-field v-model.number="form.total_amount" label="HSA amount" type="number" step="0.01" prefix="$" density="compact" />
              </div>
              <v-select v-model="form.hsa_status" :items="['Yes', 'Partially', 'No']" label="HSA eligible" density="compact" />
              <div class="d-flex ga-3 align-center">
                <v-switch v-model="form.used" label="Used for a reimbursement" color="purple" density="compact" hide-details />
                <v-text-field v-if="form.used" v-model="form.use_reason" label="Claim note" density="compact" hide-details />
              </div>
              <div v-if="canEdit" class="d-flex ga-2 mt-4">
                <v-btn type="submit" color="purple-darken-2" :loading="busy" :disabled="!dirty">Save</v-btn>
                <v-spacer />
                <v-btn v-if="!r.deleted_at" color="red" variant="text" :loading="busy" @click="remove">Delete</v-btn>
                <v-btn v-else color="green" variant="text" :loading="busy" @click="restore">Restore</v-btn>
              </div>
              <div v-if="!canEdit" class="text-caption text-medium-emphasis">You can view this account but not change it.</div>
            </v-form>
          </v-col>
        </v-row>

        <!-- Every reading, oldest first: what each model saw, item by item -->
        <div v-if="extractions.length" class="mt-6">
          <div class="text-subtitle-1 mb-2">How it was read</div>
          <v-tabs v-model="tab" density="compact">
            <v-tab v-for="e in extractions" :key="e.id" :value="e.id">
              {{ e.tier === "fast" ? "First read" : "Overnight read" }} · {{ e.model }}
              <v-icon v-if="e.id === currentExtraction" size="small" class="ml-1" title="The values above came from this reading">mdi-star</v-icon>
            </v-tab>
          </v-tabs>
          <v-window v-model="tab">
            <v-window-item v-for="e in extractions" :key="e.id" :value="e.id">
              <div class="text-body-2 my-2">
                {{ e.result.vendor }} · {{ e.result.date }} · {{ dollars(e.result.total) }} · {{ e.result.status }}
                <span v-if="e.result.confidence != null"> · {{ Math.round(e.result.confidence * 100) }}% sure</span>
              </div>
              <v-table v-if="e.result.line_items?.length" density="compact">
                <thead>
                  <tr><th>Item</th><th class="text-end">Amount</th><th>HSA?</th><th>Model's reason</th></tr>
                </thead>
                <tbody>
                  <tr v-for="(it, i) in e.result.line_items" :key="i">
                    <td>{{ it.description }}</td>
                    <td class="text-end">{{ dollars(it.amount) }}</td>
                    <td>
                      <v-checkbox-btn
                        v-if="canEdit && e.id === currentExtraction"
                        v-model="verdicts[i]"
                        :aria-label="`HSA eligible: ${it.description}`"
                      />
                      <v-icon v-else :color="it.hsa_qualified ? 'green' : 'grey'">{{ it.hsa_qualified ? "mdi-check" : "mdi-minus" }}</v-icon>
                    </td>
                    <td class="text-caption">{{ it.reason }}</td>
                  </tr>
                </tbody>
              </v-table>
              <div v-else class="text-caption text-medium-emphasis">No line items in this reading.</div>
              <div v-if="canEdit && e.id === currentExtraction && e.result.line_items?.length" class="mt-2 d-flex align-center ga-2">
                <v-btn size="small" variant="outlined" :loading="busy" @click="saveVerdicts(e)">Save item verdicts</v-btn>
                <span class="text-caption">They train future models; the amount above isn't recalculated.</span>
              </div>
            </v-window-item>
          </v-window>
        </div>
      </v-card-text>
    </v-card>
  </v-dialog>
</template>

<script setup>
import { computed, reactive, ref, watch } from "vue";
import { api } from "../services/api";
import { session } from "../stores/session";
import { dollars, reviewLabel, statusColor } from "../format";

const props = defineProps({ id: { type: Number, required: true } });
const emit = defineEmits(["close", "changed"]);

const r = ref(null);
const extractions = ref([]);
const form = reactive({});
const verdicts = ref([]);
const tab = ref(null);
const busy = ref(false);
const error = ref("");
const imageFailed = ref(false);

const canEdit = computed(() => session.canWrite);
const suggestion = computed(() => r.value?.suggestion || null);
// The reading the receipt's values came from. After a person keeps their own
// values over a suggestion this is the older reading, not the newest one,
// and item verdicts must label the reading the values came from.
const currentExtraction = computed(() => r.value?.extraction_id ?? null);

const dirty = computed(() =>
  r.value &&
  (form.vendor !== r.value.vendor ||
    form.date !== r.value.date ||
    Number(form.total_amount) !== r.value.total_amount ||
    form.hsa_status !== r.value.hsa_status ||
    form.used !== r.value.used ||
    (form.used && (form.use_reason || "") !== (r.value.use_reason || ""))),
);

function fill(rec) {
  r.value = rec;
  Object.assign(form, {
    vendor: rec.vendor,
    date: rec.date,
    total_amount: rec.total_amount,
    hsa_status: rec.hsa_status,
    used: rec.used,
    use_reason: rec.use_reason || "",
  });
}

async function load() {
  error.value = "";
  try {
    const data = await api.extractions(props.id);
    fill(data.receipt);
    extractions.value = data.extractions;
    const cur = data.extractions.find((e) => e.id === data.receipt.extraction_id) || data.extractions.at(-1);
    tab.value = cur?.id ?? null;
    verdicts.value = (cur?.result.line_items || []).map((it) => it.hsa_qualified);
  } catch (e) {
    error.value = e.message;
  }
}

async function act(fn) {
  busy.value = true;
  error.value = "";
  try {
    await fn();
    emit("changed");
    await load();
  } catch (e) {
    error.value = e.message;
  } finally {
    busy.value = false;
  }
}

const save = () =>
  act(() =>
    api.updateReceipt(props.id, {
      vendor: form.vendor,
      date: form.date,
      total_amount: Number(form.total_amount),
      hsa_status: form.hsa_status,
      used: form.used,
      ...(form.used ? { use_reason: form.use_reason } : {}),
    }),
  );
const confirm = () => act(() => api.confirm(props.id));
const decide = (action) => act(() => api.suggestion(props.id, action));
const remove = () => act(() => api.deleteReceipt(props.id));
const restore = () => act(() => api.restoreReceipt(props.id));
const saveVerdicts = (e) =>
  act(() => api.labelItems(props.id, e.result.line_items.map((_, i) => ({ index: i, hsa_qualified: !!verdicts.value[i] }))));

watch(() => props.id, load, { immediate: true });
</script>

<style scoped>
.preview {
  border: 1px solid rgba(0, 0, 0, 0.12);
  border-radius: 8px;
  min-height: 200px;
  display: flex;
  align-items: center;
  justify-content: center;
  background: #fafafa;
}
.preview a {
  display: flex;
}
.preview img {
  max-width: 100%;
  max-height: 520px;
  object-fit: contain;
}
</style>
