export function Mark({ size = 24 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="30 18 256 256" aria-hidden="true" focusable="false" fill="currentColor">
      <path d="M41 97l60-61 47 46-13 11-34-33-35 37 65 64v78h54v-78l66-66-37-35-81 78-42-44 12-10 33 30 77-78 62 61-72 71v89h-90v-89Z" />
      <path d="M149 222l-1-72 68-66 11 13-60 58v67Z" />
    </svg>
  );
}
