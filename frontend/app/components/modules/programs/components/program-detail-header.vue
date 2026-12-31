<!--
Copyright The Linux Foundation and each contributor to LFX.
SPDX-License-Identifier: MIT
-->
<template>
  <section class="border border-neutral-200 rounded-lg bg-white p-6 md:p-8">
    <detail-back-link
      :to="AppRoute.FindProgram"
      label="Programs"
      class="mb-6"
    />
    <div class="flex flex-col gap-3 lg:flex-row lg:items-start lg:justify-between">
      <div class="flex min-w-0 flex-1 flex-col gap-6 md:flex-row md:items-start">
        <lfx-avatar
          :src="program.logoUrl"
          type="organization"
          size="xlarge"
          class="!rounded-lg shrink-0"
        />

        <div class="flex min-w-0 flex-1 flex-col gap-4">
          <div class="flex flex-wrap items-center gap-3">
            <span
              v-if="program.foundation.name"
              class="text-xs text-neutral-500"
              >{{ program.foundation.name }}</span
            >
            <lfx-tag
              :variation="statusConfig.variation"
              size="small"
              type="solid"
            >
              {{ statusConfig.label }}
            </lfx-tag>
          </div>

          <h1 class="font-secondary text-xl md:text-2xl font-normal text-neutral-900 leading-tight break-words">
            {{ program.name }}
          </h1>

          <div
            v-if="program.skills.length"
            class="flex flex-wrap gap-2 flex-grow"
          >
            <lfx-tag
              v-for="skill in program.skills"
              :key="skill"
              variation="neutral"
              type="outline"
              size="small"
              :title="skill"
              class="truncate !block leading-5"
            >
              {{ skill }}
            </lfx-tag>
          </div>
          <div class="flex flex-wrap gap-2">
            <a
              v-if="program.ciiProjectId"
              :href="`https://bestpractices.coreinfrastructure.org/projects/${program.ciiProjectId}`"
              target="_blank"
              rel="noopener noreferrer"
              class="inline-flex"
            >
              <img
                :src="`https://bestpractices.coreinfrastructure.org/projects/${program.ciiProjectId}/badge`"
                :alt="`CII Best Practices badge for project ${program.ciiProjectId}`"
                class="h-5"
              />
            </a>
            <a
              v-if="safeCodeOfConductUrl"
              :href="safeCodeOfConductUrl"
              target="_blank"
              rel="noopener noreferrer"
              class="inline-flex"
            >
              <span class="ml-1 text-xs text-brand-500 hover:underline">Code of Conduct</span>
            </a>
          </div>

          <div class="flex flex-wrap items-center gap-3 pt-1">
            <lfx-button
              v-if="isAccepting && displayTerms.length === 1"
              label="Apply to This Program"
              icon="paper-plane"
              type="primary"
              button-style="rounded"
              @click="$emit('apply', displayTerms[0]!)"
            />
            <lfx-button
              v-if="program.repositoryUrl"
              label="Repository"
              icon="code-branch"
              type="outline"
              button-style="rounded"
              @click="$emit('open-repository')"
            />
            <lfx-tooltip
              v-if="program.slug"
              :content="PROGRAM_DONATE_UNAVAILABLE"
              :disabled="!donateDisabled"
              class="inline-flex"
              v-bind="donateDisabled ? donateUnavailableAttrs : {}"
            >
              <lfx-button
                label="Donate"
                icon="heart"
                icon-type="solid"
                type="transparent"
                button-style="rounded"
                :disabled="donateDisabled"
                :aria-hidden="donateDisabled || undefined"
                :class="{ 'pointer-events-none': donateDisabled }"
                @click="$emit('donate')"
              />
            </lfx-tooltip>
          </div>
        </div>
      </div>

      <aside
        v-for="term in displayTerms"
        :key="term.id"
        class="w-full shrink-0 rounded-xl bg-neutral-50 border border-neutral-100 px-4.5 py-4 lg:w-52"
      >
        <p class="text-xs font-semibold uppercase tracking-wide text-neutral-500 mb-3">
          {{ termHeading(term) }}
        </p>
        <dl class="flex flex-col gap-3">
          <div class="flex flex-col gap-1">
            <dt class="text-xxs text-neutral-500">Term</dt>
            <dd class="text-xs text-neutral-900">
              {{ formatTermLabel(term) }}
            </dd>
          </div>
          <div
            v-if="applicationDate(term).at"
            class="flex flex-col gap-1"
          >
            <dt class="text-xxs text-neutral-500">
              {{ applicationDate(term).label }}
            </dt>
            <dd class="text-xs text-neutral-900">
              {{ formatProgramDate(applicationDate(term).at!) }}
            </dd>
          </div>
          <!-- Only a paid program mentions a stipend: an unpaid one says nothing, as "No" can also mean nobody was asked. -->
          <div
            v-if="isAccepting && program.isPaid"
            class="flex flex-col gap-1"
            data-testid="program-detail-stipend"
          >
            <dt class="text-xxs text-neutral-500">Stipend</dt>
            <dd class="text-xs text-neutral-900">
              Amount determined by
              <NuxtLink
                :to="AppRoute.StipendAmounts"
                class="text-brand-500 hover:underline"
                >mentee location</NuxtLink
              >
            </dd>
          </div>
        </dl>
        <lfx-button
          v-if="displayTerms.length > 1"
          :label="`Apply for ${term.name}`"
          icon="paper-plane"
          type="primary"
          button-style="rounded"
          class="mt-3"
          @click="$emit('apply', term)"
        />
      </aside>
    </div>
  </section>
</template>

<script setup lang="ts">
import { PROGRAM_STATUS_CONFIG } from '../config/program-card.config';
import { PROGRAM_DONATE_UNAVAILABLE } from '../config/program-detail.config';
import { AppRoute } from '~/config/routes';
import type { Program, ProgramTerm } from '~/types/program.types';
import { formatTermLabel, getProgramTermDisplayStatus, sortTermsNewestFirst } from '~/utils/program-terms';

// donateDisabled: the program has no LFX Crowdfunding initiative to donate to yet.
const props = defineProps<{ program: Program; donateDisabled?: boolean }>();

// A disabled button leaves the tab order, so the tooltip wrapper stands in for it: focusing it
// shows the tooltip, and screen readers hear the same explanation.
const donateUnavailableAttrs = {
  role: 'button',
  tabindex: 0,
  'aria-disabled': 'true',
  'aria-label': `Donate. ${PROGRAM_DONATE_UNAVAILABLE}`,
};

defineEmits<{
  (e: 'open-repository' | 'donate'): void;
  (e: 'apply', term: ProgramTerm): void;
}>();

const statusConfig = computed(() => PROGRAM_STATUS_CONFIG[props.program.status]);

const safeCodeOfConductUrl = computed(() => {
  const url = props.program.codeOfConduct;
  if (!url) return '';
  try {
    const parsed = new URL(url);
    return parsed.protocol === 'https:' || parsed.protocol === 'http:' ? url : '';
  } catch {
    return '';
  }
});

const activeTerms = computed(() => props.program.activeTerms);
const isAccepting = computed(() => activeTerms.value.length > 0);
const displayTerms = computed(() => {
  if (activeTerms.value.length) return activeTerms.value.slice(0, 2);
  const newest = sortTermsNewestFirst(props.program.terms)[0];
  return newest ? [newest] : [];
});

// Same rule as the header badge and the Terms tab, so the three never disagree.
function termHeading(term: ProgramTerm): string {
  if (isAccepting.value) return 'Accepting Applications';
  switch (getProgramTermDisplayStatus(term)) {
    case 'opens-soon':
      return 'Upcoming Term';
    case 'in-progress':
      return 'Current Term';
    default:
      return 'Previous Term';
  }
}

// An upcoming term shows when applications open; any other term, when they close.
function applicationDate(term: ProgramTerm): { label: string; at?: string } {
  if (!isAccepting.value && getProgramTermDisplayStatus(term) === 'opens-soon') {
    return { label: 'Applications open', at: term.applicationsStartAt };
  }
  return {
    label: isAccepting.value ? 'Applications close' : 'Applications closed',
    at: term.applicationsCloseAt,
  };
}
</script>

<script lang="ts">
export default {
  name: 'ProgramDetailHeader',
};
</script>
