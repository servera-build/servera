/** Whether a refusal is about the new address and stands under it. The email server has an address of its own. */
export const aboutNewEmail = (why: string) => /address/.test(why) && !/server's address/.test(why)
