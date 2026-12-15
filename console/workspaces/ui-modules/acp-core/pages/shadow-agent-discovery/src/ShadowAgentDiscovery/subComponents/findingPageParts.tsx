/**
 * Copyright (c) 2026, Choreo Labs LLC. (https://choreolabs.com).
 *
 * Choreo Labs LLC licenses this file to you under the Apache License,
 * Version 2.0 (the "License"); you may not use this file except
 * in compliance with the License.
 * You may obtain a copy of the License at
 *
 * http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing,
 * software distributed under the License is distributed on an
 * "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
 * KIND, either express or implied.  See the License for the
 * specific language governing permissions and limitations
 * under the License.
 */

import { useState, type ReactNode } from "react";
import {
  Box,
  Button,
  Card,
  CardContent,
  Stack,
  Tooltip,
  Typography,
} from "@wso2/oxygen-ui";
import { Info } from "@wso2/oxygen-ui-icons-react";
import { formatRelativeTime, type ConfirmationEvent } from "@agent-management-platform/shared-component";
import { PageLayout, type PageLayoutProps } from "@agent-management-platform/views";

// The pieces a found agent's page is built from: titled cards, sidebar headings,
// relative times, long text cut to a few lines, a page layout for long titles and
// the delete confirmation.

/** One titled card of the main column, with an optional line under the title. */
export function SectionCard({
  title,
  hint,
  children,
}: {
  title: string;
  hint?: string;
  children: ReactNode;
}) {
  return (
    <Card variant="outlined">
      <CardContent>
        <Box sx={{ mb: 2 }}>
          <Typography variant="subtitle1">{title}</Typography>
          {hint && (
            <Typography variant="caption" color="text.secondary" component="p">
              {hint}
            </Typography>
          )}
        </Box>
        {children}
      </CardContent>
    </Card>
  );
}

/** A sidebar section's title, with an optional hint in a tooltip. */
export function SidebarHeading({ title, hint }: { title: string; hint?: string }) {
  return (
    <Stack direction="row" spacing={0.75} alignItems="center" sx={{ mb: 1.5 }}>
      <Typography variant="subtitle2">{title}</Typography>
      {hint && (
        <Tooltip title={hint}>
          <Box
            component="span"
            role="img"
            tabIndex={0}
            aria-label={hint}
            sx={{ display: "inline-flex", color: "text.secondary", cursor: "help" }}
          >
            <Info size={14} />
          </Box>
        </Tooltip>
      )}
    </Stack>
  );
}

/** The date and time in the viewer's locale; empty for a missing or invalid date. */
export function exactDate(iso: string | undefined): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

/** A relative time; its exact date is in a tooltip that keyboard focus also opens. */
export function TimeAgo({ iso }: { iso: string | undefined }) {
  const exact = exactDate(iso);
  return (
    <Tooltip title={exact}>
      <Box component="span" tabIndex={exact ? 0 : undefined}>
        {formatRelativeTime(iso)}
      </Box>
    </Tooltip>
  );
}

/** Lines of text shown before Show more. */
const CLAMPED_LINES = 3;

/**
 * Text cut to a few lines, with Show more and Show less. Short text, which fits, shows
 * no button (measured once rendered).
 */
export function ClampedText({ text }: { text: string }) {
  const [expanded, setExpanded] = useState(false);
  const [overflows, setOverflows] = useState(false);
  const measure = (el: HTMLElement | null) => {
    if (el && !expanded) setOverflows(el.scrollHeight > el.clientHeight + 1);
  };
  return (
    <Box>
      <Typography
        ref={measure}
        variant="body2"
        sx={{
          whiteSpace: "pre-line",
          ...(expanded
            ? {}
            : {
                display: "-webkit-box",
                WebkitLineClamp: CLAMPED_LINES,
                WebkitBoxOrient: "vertical",
                overflow: "hidden",
              }),
        }}
      >
        {text}
      </Typography>
      {(overflows || expanded) && (
        <Button
          size="small"
          variant="text"
          sx={{ mt: 0.5, px: 0 }}
          onClick={() => setExpanded(!expanded)}
        >
          {expanded ? "Show less" : "Show more"}
        </Button>
      )}
    </Box>
  );
}

/**
 * `contain: inline-size` keeps the title from widening the page header and pushing the
 * page actions off screen: the title takes the width it is given and ellipsizes.
 * `display: contents` leaves the page's own layout as it is.
 */
const LONG_TITLE_SX = {
  display: "contents",
  "& .MuiTypography-h1 > span": { contain: "inline-size" },
} as const;

/**
 * A page whose title is an agent's name, which can be long: a code agent is named with
 * its file path.
 */
export function LongTitlePageLayout(props: PageLayoutProps) {
  return (
    <Box sx={LONG_TITLE_SX}>
      <PageLayout {...props} />
    </Box>
  );
}

/** Confirms deleting one unmanaged agent. */
export function deleteAgentConfirmation(name: string, onConfirm: () => void): ConfirmationEvent {
  return {
    title: `Delete ${name}?`,
    description:
      "The agent and its evidence are deleted from Agent Manager. Nothing changes on the " +
      "platform or repository, so a later scan lists the agent again if it is still there.",
    confirmButtonText: "Delete",
    confirmButtonColor: "error",
    onConfirm,
  };
}
