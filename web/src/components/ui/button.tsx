import * as React from "react"
import { cva, type VariantProps } from "class-variance-authority"
import { cn } from "@/lib/utils"
import { Slot } from "radix-ui"

// shadcn/ui button restyled to Vitrin: pill shape, 1.5px borders, heavy weight.
const buttonVariants = cva(
  "inline-flex shrink-0 items-center justify-center gap-2 rounded-full border-[1.5px] font-extrabold whitespace-nowrap no-underline transition-colors disabled:pointer-events-none disabled:opacity-50 [&_svg]:pointer-events-none [&_svg]:shrink-0",
  {
    variants: {
      variant: {
        default: "border-btn bg-btn text-on-btn hover:opacity-90",
        outline: "border-line bg-surface text-ink hover:border-ink",
        ghost: "border-transparent bg-transparent text-ink hover:bg-surface-2",
        warn: "border-warn bg-warn text-white hover:opacity-90",
        danger: "border-destructive bg-destructive text-white hover:opacity-90 dark:text-[#17191d]",
        "danger-outline": "border-line bg-surface text-destructive hover:border-destructive",
      },
      size: {
        default: "h-[42px] px-[18px] text-sm",
        sm: "h-[34px] px-3.5 text-[13px]",
        lg: "h-12 px-[26px] text-base",
        icon: "size-11 p-0",
      },
    },
    defaultVariants: {
      variant: "default",
      size: "default",
    },
  }
)

function Button({
  className,
  variant = "default",
  size = "default",
  asChild = false,
  ...props
}: React.ComponentProps<"button"> &
  VariantProps<typeof buttonVariants> & {
    asChild?: boolean
  }) {
  const Comp = asChild ? Slot.Root : "button"

  return (
    <Comp
      data-slot="button"
      data-variant={variant}
      data-size={size}
      className={cn(buttonVariants({ variant, size, className }))}
      {...props}
    />
  )
}

export { Button }
