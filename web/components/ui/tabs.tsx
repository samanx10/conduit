"use client";

import * as React from "react";
import { cva, type VariantProps } from "class-variance-authority";
import { Tabs as TabsPrimitive } from "radix-ui";

import { cn } from "@/lib/utils";

/**
 * Two kinds of tabs, never mixed on one row:
 * - `underline`: page-level sections. A 36px row on a hairline; the active tab gets a 2px fg underline.
 * - `segmented`: small view toggles (Tree / Timeline, 7d / 30d). Flat, hairline border, no track.
 * Page navigation that changes the URL uses the same look through `tabTriggerStyles` on links.
 */
function Tabs({ className, ...props }: React.ComponentProps<typeof TabsPrimitive.Root>) {
  return <TabsPrimitive.Root data-slot="tabs" className={cn("flex flex-col gap-4", className)} {...props} />;
}

const tabsListVariants = cva("inline-flex items-center", {
  variants: {
    variant: {
      underline: "h-9 w-full gap-1 border-b border-line",
      segmented: "h-7 w-fit gap-0.5 rounded-sm border border-line-strong bg-surface p-0.5",
    },
  },
  defaultVariants: { variant: "underline" },
});

const tabTriggerVariants = cva(
  "inline-flex items-center justify-center gap-1.5 font-medium whitespace-nowrap transition-colors duration-100 ease-out outline-hidden focus-visible:outline-2 focus-visible:outline-solid focus-visible:outline-offset-2 focus-visible:outline-accent disabled:pointer-events-none disabled:opacity-50 [&_svg]:pointer-events-none [&_svg:not([class*='size-'])]:size-3.5",
  {
    variants: {
      variant: {
        underline:
          "relative -mb-px h-9 border-b-2 border-transparent px-3 text-13 text-muted hover:text-fg data-[state=active]:border-fg data-[state=active]:text-fg aria-[current=page]:border-fg aria-[current=page]:text-fg",
        segmented:
          "h-full rounded-xs px-2.5 text-xs text-muted hover:text-fg data-[state=active]:bg-active data-[state=active]:text-fg aria-[current=page]:bg-active aria-[current=page]:text-fg",
      },
    },
    defaultVariants: { variant: "underline" },
  },
);

type Variant = VariantProps<typeof tabsListVariants>["variant"];
const VariantContext = React.createContext<Variant>("underline");

function TabsList({
  className,
  variant = "underline",
  ...props
}: React.ComponentProps<typeof TabsPrimitive.List> & { variant?: Variant }) {
  return (
    <VariantContext.Provider value={variant}>
      <TabsPrimitive.List
        data-slot="tabs-list"
        data-variant={variant}
        className={cn(tabsListVariants({ variant }), className)}
        {...props}
      />
    </VariantContext.Provider>
  );
}

function TabsTrigger({ className, ...props }: React.ComponentProps<typeof TabsPrimitive.Trigger>) {
  const variant = React.useContext(VariantContext);
  return (
    <TabsPrimitive.Trigger
      data-slot="tabs-trigger"
      className={cn(tabTriggerVariants({ variant }), className)}
      {...props}
    />
  );
}

function TabsContent({ className, ...props }: React.ComponentProps<typeof TabsPrimitive.Content>) {
  return <TabsPrimitive.Content data-slot="tabs-content" className={cn("flex-1 outline-none", className)} {...props} />;
}

/** For tab rows made of <Link>s (URL tabs): same look, active via aria-current="page". */
const tabTriggerStyles = (variant: Variant = "underline") => tabTriggerVariants({ variant });
const tabListStyles = (variant: Variant = "underline") => tabsListVariants({ variant });

export { Tabs, TabsList, TabsTrigger, TabsContent, tabTriggerStyles, tabListStyles };
